package core

import (
	"context"
	"net/http"
	"time"
)

func (s *Postgres) setAccountEnabledBatch(ctx context.Context, ids []string, enabled bool) ([]accountBatchChange, error) {
	// Keep a manual disable authoritative over in-flight saves. Enabling removes
	// that override, so a later real upstream invalidation may still disable it.
	var managed *bool
	if !enabled {
		value := false
		managed = &value
	}
	rows, err := s.db.Query(ctx, `UPDATE core_accounts SET managed_enabled=$2,
 data=data || jsonb_build_object('enabled',$3::boolean,'revision',GREATEST(COALESCE((data->>'revision')::bigint,0)+1,$4::bigint)),
 updated_at=now() WHERE id=ANY($1) RETURNING id,(data->>'revision')::bigint`, ids, managed, enabled, time.Now().UnixNano())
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

func (a *API) updateAccountsEnabled(w http.ResponseWriter, r *http.Request) {
	pg, ok := a.Engine.Store.(*Postgres)
	if !ok {
		sendError(w, Err(503, "account_update_unavailable", "存储不支持批量启用/停用"))
		return
	}
	var in struct {
		IDs         []string `json:"ids"`
		AllMatching bool     `json:"all_matching"`
		accountImportDates
		accountCredentialFilter
		Search  string `json:"q"`
		Status  string `json:"status"`
		GroupID string `json:"group_id"`
		Route   string `json:"route"`
		Plan    string `json:"plan"`
		Enabled *bool  `json:"enabled"`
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
	if in.Enabled == nil {
		sendError(w, Err(400, "missing_account_update", "请指定启用或停用账号"))
		return
	}
	if !a.Engine.enabledBusy.CompareAndSwap(false, true) {
		sendError(w, Err(429, "account_enabled_busy", "已有批量启用/停用任务正在执行"))
		return
	}
	handed := false
	defer func() {
		if !handed {
			a.Engine.enabledBusy.Store(false)
		}
	}()
	ids := uniqueAccountIDs(in.IDs)
	kind := "disable"
	if *in.Enabled {
		kind = "enable"
	}
	job := newAdminJob(kind)
	job.Total = len(ids)
	if in.AllMatching {
		job.Message = "正在确定全部筛选结果的账号范围"
	}
	q := consoleQuery{CredentialsComplete: in.CredentialsComplete, Search: in.Search, Status: in.Status, GroupID: in.GroupID, Route: normalizeAccountRoute(in.Route), Plan: normalizeAccountPlan(in.Plan), ImportedFrom: imported.From, ImportedTo: imported.To}
	handed = a.startAdminJob(w, r, pg, job, func(j *adminJob) {
		defer a.Engine.enabledBusy.Store(false)
		a.runAccountsEnabled(pg, j, ids, in.AllMatching, q, *in.Enabled)
	})
}

func (a *API) runAccountsEnabled(pg *Postgres, j *adminJob, ids []string, all bool, q consoleQuery, enabled bool) {
	action, completed := "停用账号", "批量停用完成；已在执行的请求不会被强制中断"
	if enabled {
		action, completed = "启用账号", "批量启用完成；仍按真实额度、冷却状态和线路选择账号"
	}
	a.runAccountBatch(pg, j, ids, all, q, action, completed, func(ctx context.Context, page []string) ([]accountBatchChange, error) {
		changes, err := pg.setAccountEnabledBatch(ctx, page, enabled)
		if err == nil {
			for _, change := range changes {
				a.Engine.Pool.SetEnabled(change.ID, enabled)
			}
		}
		return changes, err
	})
}
