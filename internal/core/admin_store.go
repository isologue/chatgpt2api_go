package core

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5"
	"io"
)

// 身份有值时按身份去重；未知身份仍按 AT 指纹去重。在线导入不会覆盖正在使用的旋转凭据。
func (s *Postgres) InsertManagedAccounts(ctx context.Context, accounts []Account) ([]Account, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(782471902632)"); err != nil {
		return nil, err
	}
	scope := importScopeFrom(ctx)
	if err = lockImportScope(ctx, tx, scope); err != nil {
		return nil, err
	}
	groups := make([]string, len(accounts))
	for i, account := range accounts {
		groups[i], err = importedGroup(ctx, tx, scope, account)
		if err != nil {
			return nil, err
		}
	}
	names := map[string]string{}
	nameRows, err := tx.Query(ctx, "SELECT id,name FROM core_account_groups WHERE id=ANY($1)", groups)
	if err != nil {
		return nil, err
	}
	for nameRows.Next() {
		var id, name string
		if err = nameRows.Scan(&id, &name); err != nil {
			nameRows.Close()
			return nil, err
		}
		names[id] = name
	}
	err = nameRows.Err()
	nameRows.Close()
	if err != nil {
		return nil, err
	}
	var groupChanges []accountGroupAssignment
	batch := &pgx.Batch{}
	for i, a := range accounts {
		a.IdentityID = accountIdentity(a.AccessToken)
		raw, err := json.Marshal(a)
		if err != nil {
			return nil, err
		}
		batch.Queue("INSERT INTO core_accounts(id,access_fingerprint,identity_key,data,group_id) VALUES($1,$2,NULLIF($3,''),$4,$5) ON CONFLICT DO NOTHING RETURNING id", a.ID, Fingerprint(a.AccessToken), a.IdentityID, raw, groups[i])
	}
	results := tx.SendBatch(ctx, batch)
	inserted := []Account{}
	duplicates := []Account{}
	duplicateGroups := []string{}
	for i, a := range accounts {
		var id string
		err := results.QueryRow().Scan(&id)
		if err == pgx.ErrNoRows {
			duplicates = append(duplicates, a)
			duplicateGroups = append(duplicateGroups, groups[i])
			continue
		}
		if err != nil {
			results.Close()
			return nil, err
		}
		a.IdentityID = accountIdentity(a.AccessToken)
		a.GroupID, a.GroupName = groups[i], names[groups[i]]
		inserted = append(inserted, a)
	}
	if err = results.Close(); err != nil {
		return nil, err
	}
	for i, a := range duplicates {
		identity := accountIdentity(a.AccessToken)
		var existing []byte
		var currentGroup string
		err = tx.QueryRow(ctx, "SELECT data,group_id FROM core_accounts WHERE identity_key=NULLIF($1,'') OR access_fingerprint=$2 OR id=$3 ORDER BY id LIMIT 1 FOR UPDATE", identity, Fingerprint(a.AccessToken), a.ID).Scan(&existing, &currentGroup)
		if err != nil {
			return nil, err
		}
		var canonical Account
		if err = json.Unmarshal(existing, &canonical); err != nil {
			return nil, err
		}
		targetGroup := duplicateGroups[i]
		if currentGroup == defaultAccountGroup && targetGroup != currentGroup {
			if _, err = tx.Exec(ctx, "UPDATE core_accounts SET group_id=$2,updated_at=now() WHERE id=$1", canonical.ID, targetGroup); err != nil {
				return nil, err
			}
			groupChanges = append(groupChanges, accountGroupAssignment{ID: canonical.ID, GroupID: targetGroup, GroupName: names[targetGroup]})
		} else if currentGroup != targetGroup && scope != nil && scope.Stats != nil {
			scope.Stats.Conflicts++
		}
		if canonical.AccessToken == a.AccessToken && sameImportRecord(canonical, a) {
			continue
		}
		// 同名 ID 不能拿来替换不同身份；要求调用方明确处理冲突。
		if canonical.AccessToken != a.AccessToken && (identity == "" || identity != accountIdentity(canonical.AccessToken)) {
			return nil, fmt.Errorf("account ID conflicts with another identity")
		}
		raw, err := mergeLinkedAccounts(canonical, a)
		if err != nil {
			return nil, err
		}
		if _, err = tx.Exec(ctx, "UPDATE core_accounts SET data=data || $2::jsonb,updated_at=now() WHERE id=$1", canonical.ID, raw); err != nil {
			return nil, err
		}
	}
	if scope != nil && scope.PushID != "" {
		if scope.PushID == "default" {
			_, err = tx.Exec(ctx, "UPDATE core_account_push SET last_push_at=now() WHERE id=1")
		} else {
			_, err = tx.Exec(ctx, "UPDATE core_account_push_keys SET last_push_at=now() WHERE id=$1", scope.PushID)
		}
		if err != nil {
			return nil, err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	if scope != nil && scope.Stats != nil {
		scope.Stats.Groups = append(scope.Stats.Groups, groupChanges...)
	}
	return inserted, nil
}
func (s *Postgres) SetAccountEnabled(ctx context.Context, id string, enabled bool) error {
	changes, err := s.setAccountEnabledBatch(ctx, []string{id}, enabled)
	if err == nil && len(changes) == 0 {
		return pgx.ErrNoRows
	}
	return err
}

func (s *Postgres) SetAccountRouting(ctx context.Context, id string, route, plan *string) error {
	changed, err := s.setAccountRoutingBatch(ctx, []string{id}, route, plan)
	if err == nil && len(changed) == 0 {
		return pgx.ErrNoRows
	}
	return err
}

func (s *Postgres) DeleteManagedAccount(ctx context.Context, id string) error {
	tag, err := s.db.Exec(ctx, "DELETE FROM core_accounts WHERE id=$1", id)
	if err == nil && tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return err
}
func (s *Postgres) AccountIDs(ctx context.Context, after string, limit int) ([]string, error) {
	rows, err := s.db.Query(ctx, "SELECT id FROM core_accounts WHERE id>$1 ORDER BY id LIMIT $2", after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
func accountIDsMatchingQuery(ctx context.Context, after string, limit any, search, status string) (string, []any) {
	args := []any{after, accountSearchPattern(search), status, limit, selectionGroup(ctx)}
	importClause := accountImportSQL(selectedAccountImportRange(ctx), &args)
	route, plan := selectedAccountRouting(ctx)
	routeArg, planArg := len(args)+1, len(args)+2
	args = append(args, route, plan)
	return fmt.Sprintf(`SELECT id FROM core_accounts WHERE id>$1 AND ($2='' OR COALESCE(data->>'email','') ILIKE $2 OR id ILIKE $2)`+availabilitySQL("3")+accountGroupSQL(selectionGroup(ctx), "5")+importClause+accountCredentialsSQL(selectedAccountCredentials(ctx))+` AND ($%d='' OR COALESCE(NULLIF(data->>'route',''),'web')=$%d) AND ($%d='' OR COALESCE(data->>'plan','')=$%d) ORDER BY id LIMIT $4`, routeArg, routeArg, planArg, planArg), args
}
func (s *Postgres) AccountIDsMatching(ctx context.Context, after string, limit int, search, status string) ([]string, error) {
	query, args := accountIDsMatchingQuery(ctx, after, limit, search, status)
	rows, err := s.db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
func accountSearchPattern(search string) string {
	if search == "" {
		return ""
	}
	return "%" + search + "%"
}

// 计数和额度汇总复用相同条件；不包含列表游标、排序或每页数量。
func accountMatchingFilterSQL(ctx context.Context, search, status string) (string, []any) {
	args := []any{accountSearchPattern(search), status, selectionGroup(ctx)}
	importClause := accountImportSQL(selectedAccountImportRange(ctx), &args)
	route, plan := selectedAccountRouting(ctx)
	routeArg, planArg := len(args)+1, len(args)+2
	args = append(args, route, plan)
	filter := fmt.Sprintf(`($1='' OR COALESCE(data->>'email','') ILIKE $1 OR id ILIKE $1)`+availabilitySQL("2")+accountGroupSQL(selectionGroup(ctx), "3")+importClause+accountCredentialsSQL(selectedAccountCredentials(ctx))+` AND ($%d='' OR COALESCE(NULLIF(data->>'route',''),'web')=$%d) AND ($%d='' OR COALESCE(data->>'plan','')=$%d)`, routeArg, routeArg, planArg, planArg)
	return filter, args
}

func (s *Postgres) AccountCountMatching(ctx context.Context, search, status string) (int, error) {
	filter, args := accountMatchingFilterSQL(ctx, search, status)
	var count int
	err := s.db.QueryRow(ctx, "SELECT count(*) FROM core_accounts WHERE "+filter, args...).Scan(&count)
	return count, err
}
func (s *Postgres) DeleteManagedAccounts(ctx context.Context, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return []string{}, nil
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, "DELETE FROM core_accounts WHERE id=ANY($1) RETURNING id", ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	deleted := make([]string, 0, len(ids))
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		deleted = append(deleted, id)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	return deleted, nil
}
func (s *Postgres) AccountCount(ctx context.Context) (int, error) {
	var count int
	err := s.db.QueryRow(ctx, "SELECT count(*) FROM core_accounts").Scan(&count)
	return count, err
}
func (s *Postgres) SaveAdminJob(ctx context.Context, j adminJob) error {
	raw, err := json.Marshal(j)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, "INSERT INTO core_admin_jobs(id,kind,status,data) VALUES($1,$2,$3,$4) ON CONFLICT(id) DO UPDATE SET status=excluded.status,data=excluded.data,updated_at=now()", j.ID, j.Kind, j.Status, raw)
	return err
}
func (s *Postgres) GetAdminJob(ctx context.Context, id string) (adminJob, error) {
	var j adminJob
	var raw []byte
	err := s.db.QueryRow(ctx, "SELECT data FROM core_admin_jobs WHERE id=$1", id).Scan(&raw)
	if err != nil {
		return j, err
	}
	err = json.Unmarshal(raw, &j)
	return j, err
}
func (s *Postgres) ListAdminJobs(ctx context.Context) ([]adminJob, error) {
	return s.listAdminJobs(ctx, notificationJobsQuery(false))
}
func (s *Postgres) ListAccountJobs(ctx context.Context) ([]adminJob, error) {
	return s.listAdminJobs(ctx, notificationJobsQuery(true))
}

func notificationJobsQuery(accountsOnly bool) string {
	accountKinds := ""
	if accountsOnly {
		accountKinds = " AND kind IN ('import','push','verify','refresh_at','delete','move_group','delete_group','password_login','routing','enable','disable')"
	}
	// 两个分支各取最多 20 条，分别利用进行中登录的局部索引和普通时间索引；
	// 只对最多 40 条候选排序，避免对整个通知历史按表达式排序。
	return `SELECT data FROM (
 (SELECT data,created_at,id,true AS pinned FROM core_admin_jobs
  WHERE kind='password_login' AND status IN ('running','pausing','paused','stopping')
  ORDER BY created_at DESC,id DESC LIMIT 20)
 UNION ALL
 (SELECT data,created_at,id,false AS pinned FROM core_admin_jobs
  WHERE NOT(kind='password_login' AND status IN ('running','pausing','paused','stopping'))` + accountKinds + `
  ORDER BY created_at DESC,id DESC LIMIT 20)
) notification_jobs ORDER BY pinned DESC,created_at DESC,id DESC LIMIT 20`
}
func (s *Postgres) latestCleanupJobs(ctx context.Context) ([]adminJob, error) {
	return s.listAdminJobs(ctx, "SELECT DISTINCT ON (kind) data FROM core_admin_jobs WHERE kind IN ('cleanup_images','cleanup_logs') ORDER BY kind,created_at DESC,id DESC")
}
func (s *Postgres) listAdminJobs(ctx context.Context, query string) ([]adminJob, error) {
	rows, err := s.db.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []adminJob{}
	for rows.Next() {
		var raw []byte
		var j adminJob
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(raw, &j); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}
func (s *Postgres) RecoverAdminJobs(ctx context.Context) error {
	if err := s.recoverControlledPasswordLoginJobs(ctx); err != nil {
		return err
	}
	if _, err := s.db.Exec(ctx, `UPDATE core_account_logins SET status=CASE WHEN tokens IS NULL THEN 'interrupted' ELSE 'credentials_ready' END,
 stage='',error_code='login_interrupted',message='服务重启中断了登录任务，可重试；已取得的凭据会优先保存',updated_at=now()
 WHERE status IN ('pending','running') AND NOT EXISTS(SELECT 1 FROM core_admin_jobs j WHERE j.id=job_id AND j.data->>'login_control'='true')`); err != nil {
		return err
	}
	_, err := s.db.Exec(ctx, "UPDATE core_admin_jobs SET status='failed',data=data || jsonb_build_object('status','failed','message','服务重启中断了任务，已完成的导入或校验结果保留，可重新提交','updated_at',now()),updated_at=now() WHERE status='running' AND NOT(kind='password_login' AND COALESCE(data->>'login_control','false')='true')")
	return err
}

// ExportAccounts streams the latest account JSON from PostgreSQL. It deliberately
// does not redact credentials: this endpoint is protected by CORE_ADMIN_KEY and
// is intended for an operator-controlled backup/migration download.
func (s *Postgres) ExportAccounts(ctx context.Context, w io.Writer) error {
	q := exportSelection(ctx)
	args := []any{q.Search, q.Status, q.GroupID, q.Route, q.Plan}
	importClause := accountImportSQL(accountImportRange{q.ImportedFrom, q.ImportedTo}, &args)
	rows, err := s.db.Query(ctx, `SELECT data || jsonb_build_object('imported_at',imported_at,'enabled',COALESCE(managed_enabled,(data->>'enabled')::boolean,false),'group_id',group_id,'group_name',(SELECT name FROM core_account_groups WHERE id=group_id),'group_description',(SELECT description FROM core_account_groups WHERE id=group_id)) FROM core_accounts WHERE ($1='' OR COALESCE(data->>'email','') ILIKE '%'||$1||'%' OR id ILIKE '%'||$1||'%')`+availabilitySQL("2")+accountGroupSQL(q.GroupID, "3")+importClause+accountCredentialsSQL(q.CredentialsComplete)+` AND ($4='' OR COALESCE(NULLIF(data->>'route',''),'web')=$4) AND ($5='' OR COALESCE(data->>'plan','')=$5) ORDER BY id`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	if _, err = io.WriteString(w, "[\n"); err != nil {
		return err
	}
	first := true
	for rows.Next() {
		var raw []byte
		if err = rows.Scan(&raw); err != nil {
			return err
		}
		if !first {
			if _, err = io.WriteString(w, ",\n"); err != nil {
				return err
			}
		}
		if _, err = w.Write(raw); err != nil {
			return err
		}
		first = false
	}
	if err = rows.Err(); err != nil {
		return err
	}
	_, err = io.WriteString(w, "\n]\n")
	return err
}

func (s *Postgres) ExportAccountCredentials(ctx context.Context, w io.Writer) error {
	q := exportSelection(ctx)
	args := []any{q.Search, q.Status, q.GroupID, q.Route, q.Plan}
	importClause := accountImportSQL(accountImportRange{q.ImportedFrom, q.ImportedTo}, &args)
	where := ` WHERE ($1='' OR COALESCE(data->>'email','') ILIKE '%'||$1||'%' OR id ILIKE '%'||$1||'%')` +
		availabilitySQL("2") + accountGroupSQL(q.GroupID, "3") + importClause + accountCredentialsSQL(q.CredentialsComplete) +
		` AND ($4='' OR COALESCE(NULLIF(data->>'route',''),'web')=$4) AND ($5='' OR COALESCE(data->>'plan','')=$5)`
	field := func(key string) string {
		return `(CASE WHEN jsonb_typeof(data->'` + key + `')='string' THEN data->>'` + key +
			`' WHEN jsonb_typeof(data->'extra'->'` + key + `')='string' THEN data->'extra'->>'` + key +
			`' ELSE '' END)`
	}
	email, password, totp := field("email"), field("password"), field("totp_secret")
	eligible := ` AND ` + email + `<>'' AND ` + password + `<>'' AND ` + totp + `<>''` +
		` AND position('----' in ` + email + `)=0 AND position('----' in ` + password + `)=0 AND position('----' in ` + totp + `)=0` +
		` AND ` + email + ` !~ E'[\\r\\n]' AND ` + password + ` !~ E'[\\r\\n]' AND ` + totp + ` !~ E'[\\r\\n]'`
	rows, err := s.db.Query(ctx, `SELECT `+email+`,`+password+`,`+totp+` FROM core_accounts`+where+eligible+` ORDER BY id`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var address, secret, otp string
		if err = rows.Scan(&address, &secret, &otp); err != nil {
			return err
		}
		if _, err = fmt.Fprintf(w, "%s----%s----%s\n", address, secret, otp); err != nil {
			return err
		}
	}
	return rows.Err()
}
