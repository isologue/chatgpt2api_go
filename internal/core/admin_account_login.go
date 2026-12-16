package core

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func (a *API) registerPasswordLogin(m *http.ServeMux) {
	m.HandleFunc("GET /admin/accounts/password-login", a.admin(a.listPasswordLogins))
	m.HandleFunc("POST /admin/accounts/password-login", a.admin(a.startPasswordLogin))
	m.HandleFunc("POST /admin/accounts/password-login/preview", a.admin(a.previewPasswordLogin))
	m.HandleFunc("DELETE /admin/accounts/password-login/{id}", a.admin(a.deletePasswordLogin))
}
func (a *API) loginStore(w http.ResponseWriter) (*Postgres, bool) {
	pg, ok := a.Engine.Store.(*Postgres)
	_, native := a.Engine.Generator.(*Native)
	if !ok || !native {
		sendError(w, Err(400, "password_login_unavailable", "账号密码登录需要 PostgreSQL 和真实上游模式"))
		return nil, false
	}
	return pg, true
}
func (a *API) listPasswordLogins(w http.ResponseWriter, r *http.Request) {
	pg, ok := a.loginStore(w)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	items, err := pg.loginRecords(ctx, r.URL.Query().Get("before"), 51)
	if err != nil {
		managementError(w, err)
		return
	}
	next := ""
	if len(items) > 50 {
		items = items[:50]
		next = items[len(items)-1].ID
	}
	sendJSON(w, 200, map[string]any{"items": items, "next_cursor": next})
}

type passwordLoginRequest struct {
	Accounts       []passwordLoginInput `json:"accounts"`
	AccountsText   *string              `json:"accounts_text"`
	SourceFilename string               `json:"source_filename"`
	IDs            []string             `json:"ids"`
	GroupID        string               `json:"group_id"`
	Route          string               `json:"route"`
	Concurrency    int                  `json:"concurrency"`
	TimeoutSeconds int64                `json:"timeout_seconds"`
}

func (in *passwordLoginRequest) setDefaults() {
	if in.Concurrency == 0 {
		in.Concurrency = 3
	}
	if in.TimeoutSeconds == 0 {
		in.TimeoutSeconds = 180
	}
}

func (a *API) startPasswordLogin(w http.ResponseWriter, r *http.Request) {
	pg, ok := a.loginStore(w)
	if !ok {
		return
	}
	in, err := readPasswordLoginRequest(w, r, a.Engine.CurrentConfig().importLimit())
	if err != nil {
		sendError(w, AsError(err))
		return
	}
	if in.Concurrency < 0 || in.TimeoutSeconds < 0 || in.TimeoutSeconds > int64((1<<63-1)/int64(time.Second)) {
		sendError(w, Err(400, "invalid_login_options", "并发和超时需要填写有效的正整数"))
		return
	}
	in.setDefaults()
	if err := checkLoginRuntime(); err != nil {
		sendError(w, AsError(err))
		return
	}
	e := a.Engine
	if !e.loginBusy.CompareAndSwap(false, true) {
		sendError(w, Err(409, "login_busy", "已有账号密码登录任务正在执行，请稍后重试"))
		return
	}
	handed := false
	var reservedIDs []string
	job := newAdminJob("password_login")
	defer func() {
		if !handed {
			for _, id := range reservedIDs {
				a.setPasswordLoginState(pg, id, "interrupted", "", "login_not_started", "任务未能启动，请重试", "")
			}
			e.loginBusy.Store(false)
		}
	}()
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	validatedGroups := map[string]bool{}
	validateGroup := func(group string) error {
		if validatedGroups[group] {
			return nil
		}
		if err := a.validateOAuthGroup(ctx, group); err != nil {
			return err
		}
		validatedGroups[group] = true
		return nil
	}
	seen := map[string]bool{}
	for i := range in.Accounts {
		item := &in.Accounts[i]
		if in.GroupID != "" {
			item.GroupID = in.GroupID
		}
		if err := normalizePasswordLogin(item); err != nil {
			sendError(w, AsError(err))
			return
		}
		identity := item.Email + "\x00" + item.Route
		if seen[identity] {
			sendError(w, Err(400, "duplicate_login_email", "同一批次不能重复提交同一邮箱和线路"))
			return
		}
		seen[identity] = true
		if err := validateGroup(item.GroupID); err != nil {
			sendError(w, AsError(err))
			return
		}
	}
	seen = map[string]bool{}
	for _, id := range in.IDs {
		if !validLoginID(id) || seen[id] {
			sendError(w, Err(400, "invalid_login_id", "待登录记录 ID 无效或重复"))
			return
		}
		seen[id] = true
		item, _, err := pg.loadLoginInput(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			sendError(w, Err(404, "login_not_found", "待登录记录不存在"))
			return
		}
		if err != nil {
			managementError(w, err)
			return
		}
		var status string
		if err = pg.db.QueryRow(ctx, "SELECT status FROM core_account_logins WHERE id=$1", id).Scan(&status); err != nil {
			managementError(w, err)
			return
		}
		if status == "succeeded" {
			sendError(w, Err(409, "login_already_succeeded", "该记录已成功入池，如需重新登录，请重新提交账号密码"))
			return
		}
		if err = validateGroup(item.GroupID); err != nil {
			sendError(w, AsError(err))
			return
		}
	}
	ids := append([]string(nil), in.IDs...)
	for _, item := range in.Accounts {
		// Successful records start a fresh authorization when resubmitted.
		// Remove a leftover recovery copy before clearing their cached token.
		var priorID, priorStatus string
		lookupErr := pg.db.QueryRow(ctx, "SELECT id,status FROM core_account_logins WHERE email=$1 AND route=$2", item.Email, item.Route).Scan(&priorID, &priorStatus)
		if lookupErr != nil && !errors.Is(lookupErr, pgx.ErrNoRows) {
			managementError(w, lookupErr)
			return
		}
		if priorStatus == "succeeded" {
			if err := os.Remove(a.loginRecoveryPath(priorID)); err != nil && !errors.Is(err, os.ErrNotExist) {
				sendError(w, Err(503, "login_recovery_failed", "清理旧凭据恢复文件失败，未开始新的登录"))
				return
			}
		}
		id, err := pg.saveLoginInput(ctx, item)
		if err != nil {
			managementError(w, err)
			return
		}
		ids = append(ids, id)
		reservedIDs = append(reservedIDs, id)
	}
	for _, id := range ids {
		if _, err := pg.db.Exec(ctx, `UPDATE core_account_logins SET status='pending',stage='等待登录',job_id=$2,error_code='',message='',updated_at=now() WHERE id=$1`, id, job.ID); err != nil {
			managementError(w, err)
			return
		}
		if len(in.Accounts) == 0 {
			reservedIDs = append(reservedIDs, id)
		}
	}
	job.Total = len(ids)
	handed = a.startAdminJob(w, r, pg, job, func(j *adminJob) {
		defer e.loginBusy.Store(false)
		type result struct {
			id, email string
			err       error
		}
		workers := min(in.Concurrency, len(ids))
		queue := make(chan string)
		results := make(chan result, workers)
		var wg sync.WaitGroup
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for id := range queue {
					email, err := a.runPasswordLogin(pg, id, time.Duration(in.TimeoutSeconds)*time.Second)
					results <- result{id, email, err}
				}
			}()
		}
		go func() {
			defer close(queue)
			for _, id := range ids {
				select {
				case <-e.root.Done():
					return
				case queue <- id:
				}
			}
		}()
		go func() { wg.Wait(); close(results) }()
		for res := range results {
			j.Processed++
			if res.err == nil {
				j.Succeeded++
			} else if loginWaiting(res.err) {
				j.Waiting++
				if len(j.Errors) < 100 {
					j.Errors = append(j.Errors, adminJobError{Kind: "waiting_verification", AccountID: res.id, Email: res.email, Message: AsError(res.err).Message})
				}
			} else {
				jobFailure(j, res.id, res.email, AsError(res.err).Message)
			}
			a.saveJob(pg, j)
		}
		j.Status = "completed"
		if e.root.Err() != nil {
			j.Status = "failed"
			j.Message = "服务停止中断了任务，已保存的凭据和入池结果保留，可重新提交"
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_, cleanupErr := pg.db.Exec(cleanupCtx, `UPDATE core_account_logins SET status='interrupted',stage='',error_code='login_interrupted',message='服务停止，任务未执行，可重试',updated_at=now() WHERE job_id=$1 AND status='pending'`, j.ID)
			cancel()
			if cleanupErr != nil {
				e.Stats.PersistenceErrors.Add(1)
			}
		}
		a.saveJob(pg, j)
	})
}
func loginWaiting(err error) bool {
	switch AsError(err).Code {
	case "login_email_verification_required", "login_phone_verification_required", "login_profile_required", "login_totp_required", "login_interactive_required", "login_workspace_required", "login_verification_required":
		return true
	}
	return false
}
func validLoginID(id string) bool {
	_, err := uuid.Parse(strings.TrimPrefix(id, "login_"))
	return strings.HasPrefix(id, "login_") && err == nil
}
func (a *API) setPasswordLoginState(pg *Postgres, id, status, stage, code, message, account string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := pg.setLoginState(ctx, id, status, stage, code, message, account)
	if err != nil {
		a.Engine.Stats.PersistenceErrors.Add(1)
	}
	return err
}
func (a *API) loginRecoveryPath(id string) string {
	return filepath.Join(a.Engine.CurrentConfig().ImageDir, ".login-recovery", id+".json")
}
func (a *API) recoverLoginTokens(id string) (json.RawMessage, error) {
	raw, err := os.ReadFile(a.loginRecoveryPath(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, Err(503, "login_recovery_failed", "读取已取得的凭据恢复文件失败，已停止重新登录")
	}
	var row map[string]any
	if json.Unmarshal(raw, &row) != nil || str(row["access_token"]) == "" || str(row["refresh_token"]) == "" {
		return nil, Err(503, "login_recovery_failed", "凭据恢复文件不完整，已停止重新登录")
	}
	return raw, nil
}
func (a *API) keepLoginTokens(pg *Postgres, id string, tokens json.RawMessage) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tag, err := pg.db.Exec(ctx, `UPDATE core_account_logins SET tokens=$2,status='credentials_ready',stage='正在保存凭据',updated_at=now() WHERE id=$1`, id, []byte(tokens))
	if err == nil && tag.RowsAffected() == 1 {
		return nil
	}
	a.Engine.Stats.PersistenceErrors.Add(1)
	path := a.loginRecoveryPath(id)
	if err = os.MkdirAll(filepath.Dir(path), 0700); err == nil {
		err = writeLoginRecovery(path, tokens)
	}
	if err != nil {
		return Err(503, "login_tokens_persistence_failed", "已取得凭据，但数据库和本地恢复文件均保存失败，请检查存储后重新授权")
	}
	return Err(503, "login_tokens_recovery_saved", "已取得凭据，数据库保存失败，凭据已保存在持久卷 .login-recovery 目录；重试会优先保存这份凭据")
}
func (a *API) runPasswordLogin(pg *Postgres, id string, timeout time.Duration) (email string, err error) {
	var in passwordLoginInput
	defer func() {
		if err != nil {
			status := "failed"
			if loginWaiting(err) {
				status = "waiting_verification"
			}
			if a.Engine.root.Err() != nil {
				status = "interrupted"
			}
			apiErr := AsError(err)
			a.setPasswordLoginState(pg, id, status, "", apiErr.Code, apiErr.Message, "")
		}
	}()
	ctx, cancel := context.WithTimeout(a.Engine.root, timeout)
	defer cancel()
	in, tokens, err := pg.loadLoginInput(ctx, id)
	if err != nil {
		return "", Err(503, "login_read_failed", "读取待登录凭据失败，请稍后重试")
	}
	email = in.Email
	if err = normalizePasswordLogin(&in); err != nil {
		return email, err
	}
	if err = a.validateOAuthGroup(ctx, in.GroupID); err != nil {
		return email, err
	}
	if len(tokens) == 0 {
		tokens, err = a.recoverLoginTokens(id)
		if err != nil {
			return email, err
		}
	}
	if len(tokens) == 0 {
		if err = a.setPasswordLoginState(pg, id, "running", "正在建立登录会话", "", "", ""); err != nil {
			return email, Err(503, "login_storage_failed", "无法保存任务状态，请稍后重试")
		}
		ctx = context.WithValue(ctx, configKey{}, a.Engine.CurrentConfig())
		tokens, err = a.Engine.Generator.(*Native).passwordLogin(ctx, in, func(stage string) { a.setPasswordLoginState(pg, id, "running", stage, "", "", "") })
		if err != nil {
			if ctx.Err() != nil {
				return email, Err(504, "login_timeout", "账号登录超时或服务已停止，请稍后重试")
			}
			return email, err
		}
	}
	// A retry may select a different active destination for a not-yet-installed record.
	var credentialRow map[string]any
	if json.Unmarshal(tokens, &credentialRow) != nil {
		return email, Err(503, "login_recovery_failed", "已取得的凭据格式无效")
	}
	provider, ok := newAccountOAuthManager().providers[in.Route]
	if !ok || str(credentialRow["route"]) != in.Route || str(credentialRow["client_id"]) != provider.ClientID {
		return email, Err(409, "login_route_mismatch", "已保存凭据的线路或客户端不匹配，请重新授权；未修改号池凭据")
	}
	credentialRow["group_id"] = in.GroupID
	if len(in.SourceRecord) > 0 {
		credentialRow["source_record"] = in.SourceRecord
	}
	tokens = compactJSON(credentialRow)
	if err = a.keepLoginTokens(pg, id, tokens); err != nil {
		return email, err
	}
	// Saving rotating credentials has its own budget even if the caller disconnected.
	saveCtx, saveCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer saveCancel()
	accountID, saveErr := a.installLoginAccount(saveCtx, pg, tokens)
	if saveErr != nil {
		var known *APIError
		if errors.As(saveErr, &known) {
			return email, known
		}
		return email, Err(503, "login_install_failed", "已取得凭据，但保存到号池失败；重试会直接保存已有凭据，不会重复登录")
	}
	if err = a.setPasswordLoginState(pg, id, "succeeded", "已获取 AT / RT 并保存到号池", "", "", accountID); err != nil {
		return email, Err(503, "login_storage_failed", "凭据已入池，任务状态写入失败，可重试确认")
	}
	_ = os.Remove(a.loginRecoveryPath(id))
	return email, nil
}
func (a *API) deletePasswordLogin(w http.ResponseWriter, r *http.Request) {
	pg, ok := a.loginStore(w)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !validLoginID(id) {
		sendError(w, Err(400, "invalid_login_id", "待登录记录 ID 无效"))
		return
	}
	if !a.Engine.loginBusy.CompareAndSwap(false, true) {
		sendError(w, Err(409, "login_busy", "请等待账号登录任务结束后再删除记录"))
		return
	}
	defer a.Engine.loginBusy.Store(false)
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	tag, err := pg.db.Exec(ctx, "DELETE FROM core_account_logins WHERE id=$1", id)
	if err != nil {
		managementError(w, err)
		return
	}
	if tag.RowsAffected() == 0 {
		sendError(w, Err(404, "login_not_found", "待登录记录不存在"))
		return
	}
	_ = os.Remove(a.loginRecoveryPath(id))
	sendJSON(w, 200, map[string]bool{"deleted": true})
}

// Write and sync before renaming so a crash cannot expose a half-written RT.
func writeLoginRecovery(path string, tokens []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".credentials-*")
	if err != nil {
		return err
	}
	temp := file.Name()
	defer os.Remove(temp)
	if err = file.Chmod(0600); err == nil {
		_, err = file.Write(tokens)
	}
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(temp, path)
}
