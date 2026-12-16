package core

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)

type accountBatchChange struct {
	ID       string
	Revision int64
}

// Patch only requested labels inside PostgreSQL: no full account JSON round
// trip, no loss of integer precision or credentials, one statement per batch.
func (s *Postgres) setAccountRoutingBatch(ctx context.Context, ids []string, route, plan *string) ([]accountBatchChange, error) {
	patch := map[string]string{}
	if route != nil {
		patch["route"] = *route
	}
	if plan != nil {
		patch["plan"] = *plan
	}
	if len(patch) == 0 {
		return nil, fmt.Errorf("empty routing patch")
	}
	rows, err := s.db.Query(ctx, `UPDATE core_accounts SET
 data=data || $2::jsonb || jsonb_build_object('revision',GREATEST(COALESCE((data->>'revision')::bigint,0)+1,$3::bigint)),
 updated_at=now() WHERE id=ANY($1) RETURNING id,(data->>'revision')::bigint`, ids, compactJSON(patch), time.Now().UnixNano())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	changes := make([]accountBatchChange, 0, len(ids))
	for rows.Next() {
		var change accountBatchChange
		if err = rows.Scan(&change.ID, &change.Revision); err != nil {
			return nil, err
		}
		changes = append(changes, change)
	}
	return changes, rows.Err()
}

// One SELECT fixes membership before edits change route/plan/status filters.
// Disk-backed IDs avoid retaining a large account selection in process memory.
func (s *Postgres) snapshotAccountSelection(ctx context.Context, q consoleQuery) (*os.File, int, error) {
	file, err := os.CreateTemp("", "c2go-account-selection-*.jsonl")
	if err != nil {
		return nil, 0, err
	}
	success := false
	defer func() {
		if !success {
			file.Close()
			os.Remove(file.Name())
		}
	}()
	query, args := accountIDsMatchingQuery(withAccountQuery(ctx, q), "", nil, q.Search, q.Status)
	rows, err := s.db.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	writer := bufio.NewWriter(file)
	encoder := json.NewEncoder(writer)
	total := 0
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nil, 0, err
		}
		if err = encoder.Encode(id); err != nil {
			return nil, 0, err
		}
		total++
	}
	if err = rows.Err(); err != nil {
		return nil, 0, err
	}
	if err = writer.Flush(); err != nil {
		return nil, 0, err
	}
	if _, err = file.Seek(0, io.SeekStart); err != nil {
		return nil, 0, err
	}
	success = true
	return file, total, nil
}

func (a *API) updateAccountsRouting(w http.ResponseWriter, r *http.Request) {
	pg, ok := a.Engine.Store.(*Postgres)
	if !ok {
		sendError(w, Err(503, "routing_update_unavailable", "存储不支持批量线路/套餐修改"))
		return
	}
	var in struct {
		IDs         []string `json:"ids"`
		AllMatching bool     `json:"all_matching"`
		accountImportDates
		accountCredentialFilter
		Search      string  `json:"q"`
		Status      string  `json:"status"`
		GroupID     string  `json:"group_id"`
		Route       string  `json:"route"`
		Plan        string  `json:"plan"`
		TargetRoute *string `json:"target_route"`
		TargetPlan  *string `json:"target_plan"`
	}
	if !decodeAdmin(w, r, &in, 4<<20) {
		return
	}
	if err := in.accountCredentialFilter.validate(); err != nil {
		sendError(w, AsError(err))
		return
	}
	if !validGroupSelection(in.IDs, in.AllMatching, in.Search, in.Status, in.GroupID) || !validAccountRouting(in.Route, in.Plan) {
		sendError(w, Err(400, "invalid_selection", "请选择账号或全部筛选结果，并提供有效筛选条件"))
		return
	}
	imported, err := parseAccountImportRange(in.ImportedFrom, in.ImportedTo)
	if err != nil {
		sendError(w, AsError(err))
		return
	}
	if in.TargetRoute == nil && in.TargetPlan == nil {
		sendError(w, Err(400, "missing_account_update", "请选择要修改的线路或套餐"))
		return
	}
	if in.TargetRoute != nil {
		value := normalizeAccountRoute(*in.TargetRoute)
		if value == "" {
			sendError(w, Err(400, "invalid_route", "目标线路仅支持 Web 或 Codex"))
			return
		}
		in.TargetRoute = &value
	}
	if in.TargetPlan != nil {
		value := normalizeAccountPlan(*in.TargetPlan)
		if value == "" {
			sendError(w, Err(400, "invalid_plan", "目标套餐仅支持 free、plus、pro、team 或 enterprise"))
			return
		}
		in.TargetPlan = &value
	}
	if !a.Engine.routingBusy.CompareAndSwap(false, true) {
		sendError(w, Err(429, "routing_busy", "已有批量线路/套餐修改任务正在执行"))
		return
	}
	handed := false
	defer func() {
		if !handed {
			a.Engine.routingBusy.Store(false)
		}
	}()
	ids := uniqueAccountIDs(in.IDs)
	job := newAdminJob("routing")
	job.Total = len(ids)
	if in.AllMatching {
		job.Message = "正在确定全部筛选结果的账号范围"
	}
	q := consoleQuery{CredentialsComplete: in.CredentialsComplete, Search: in.Search, Status: in.Status, GroupID: in.GroupID, Route: normalizeAccountRoute(in.Route), Plan: normalizeAccountPlan(in.Plan), ImportedFrom: imported.From, ImportedTo: imported.To}
	handed = a.startAdminJob(w, r, pg, job, func(j *adminJob) {
		defer a.Engine.routingBusy.Store(false)
		a.runAccountsRouting(pg, j, ids, in.AllMatching, q, in.TargetRoute, in.TargetPlan)
	})
}

func (a *API) runAccountsRouting(pg *Postgres, j *adminJob, ids []string, all bool, q consoleQuery, route, plan *string) {
	a.runAccountBatch(pg, j, ids, all, q, "修改线路/套餐", "线路/套餐修改完成；未转换凭据，未向上游修改订阅", func(ctx context.Context, page []string) ([]accountBatchChange, error) {
		changes, err := pg.setAccountRoutingBatch(ctx, page, route, plan)
		if err == nil {
			for _, change := range changes {
				a.Engine.Pool.updateRoutingFields(change.ID, route, plan, change.Revision)
			}
		}
		return changes, err
	})
}

// Snapshot selection once, then update bounded batches under the shared account
// operation lock. No network requests, credential changes or long-lived pool lock.
func (a *API) runAccountBatch(pg *Postgres, j *adminJob, ids []string, all bool, q consoleQuery, action, completed string, apply func(context.Context, []string) ([]accountBatchChange, error)) {
	fail := func(message string) { j.Status = "failed"; j.Message = message; a.saveJob(pg, j) }
	var decoder *json.Decoder
	if all {
		ctx, cancel := context.WithTimeout(a.Engine.root, 5*time.Minute)
		file, total, err := pg.snapshotAccountSelection(ctx, q)
		cancel()
		if err != nil {
			fail("读取筛选账号失败，尚未修改账号")
			return
		}
		defer func() { file.Close(); os.Remove(file.Name()) }()
		decoder = json.NewDecoder(bufio.NewReader(file))
		j.Total = total
		j.Message = "已确定账号范围，正在分批" + action
		if !a.saveJob(pg, j) {
			return
		}
	}
	for {
		if a.Engine.root.Err() != nil {
			fail("服务停止，已完成批次保留，未完成账号未修改")
			return
		}
		page := make([]string, 0, 200)
		if all {
			for len(page) < 200 {
				var id string
				err := decoder.Decode(&id)
				if err == io.EOF {
					break
				}
				if err != nil {
					fail("读取账号范围失败，已完成批次保留")
					return
				}
				page = append(page, id)
			}
		} else {
			n := min(200, len(ids))
			page = append(page, ids[:n]...)
			ids = ids[n:]
		}
		if len(page) == 0 {
			break
		}
		a.Engine.accountOps.Lock()
		ctx, cancel := context.WithTimeout(a.Engine.root, 15*time.Second)
		changes, err := apply(ctx, page)
		cancel()
		a.Engine.accountOps.Unlock()
		if err != nil {
			fail("批量修改中断，已完成批次保留，可重新选择剩余账号重试")
			return
		}
		j.Processed += len(page)
		j.Succeeded += len(changes)
		present := make(map[string]bool, len(changes))
		for _, change := range changes {
			present[change.ID] = true
		}
		for _, id := range page {
			if !present[id] {
				jobFailure(j, id, "", "账号已不存在，未修改")
			}
		}
		if !a.saveJob(pg, j) {
			return
		}
	}
	j.Status = "completed"
	j.Message = completed
	a.saveJob(pg, j)
}
