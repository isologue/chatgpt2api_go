package core

import (
	"context"
	"net/http"
	"time"
)

type accountQuotaSummary struct {
	TotalAccounts            int64     `json:"total_accounts"`
	QuotaTotal               float64   `json:"quota_total"`
	QuotaKnownAccounts       int64     `json:"quota_known_accounts"`
	QuotaUnknownAccounts     int64     `json:"quota_unknown_accounts"`
	AvailableAccounts        int64     `json:"available_accounts"`
	AvailableQuotaTotal      float64   `json:"available_quota_total"`
	AvailableQuotaKnownCount int64     `json:"available_quota_known_accounts"`
	UpdatedAt                time.Time `json:"updated_at"`
}

type accountQuotaSummaryReader interface {
	AccountQuotaSummary(context.Context, consoleQuery) (accountQuotaSummary, error)
}

func (s *Postgres) AccountQuotaSummary(ctx context.Context, q consoleQuery) (accountQuotaSummary, error) {
	var out accountQuotaSummary
	if !validAccountSelection(q.Search, q.Status) || !validAccountRouting(q.Route, q.Plan) || len(q.GroupID) > 256 {
		return out, Err(400, "invalid_selection", "账号筛选无效")
	}
	if err := (accountCredentialFilter{q.CredentialsComplete}).validate(); err != nil {
		return out, err
	}
	filter, args := accountMatchingFilterSQL(withAccountQuery(ctx, q), q.Search, q.Status)
	// 聚合在数据库内完成，不向应用加载整个账号池或敏感字段。
	// NULL、负数和非数值额度是未知，不能将其伪装为真实的零额度。
	err := s.db.QueryRow(ctx, `WITH scoped AS (
	 SELECT CASE WHEN jsonb_typeof(data->'quota')='number' THEN
	  CASE WHEN (data->>'quota')::numeric>=0 THEN (data->>'quota')::numeric END
	 END AS quota, `+accountAvailableSQL()+` AS available FROM core_accounts WHERE `+filter+`
	) SELECT count(*),COALESCE(sum(quota),0)::double precision,count(quota),count(*)-count(quota),
	 count(*) FILTER (WHERE available),COALESCE(sum(quota) FILTER (WHERE available),0)::double precision,
	 count(quota) FILTER (WHERE available) FROM scoped`, args...).Scan(
		&out.TotalAccounts, &out.QuotaTotal, &out.QuotaKnownAccounts, &out.QuotaUnknownAccounts,
		&out.AvailableAccounts, &out.AvailableQuotaTotal, &out.AvailableQuotaKnownCount)
	if err == nil {
		out.UpdatedAt = time.Now().UTC()
	}
	return out, err
}

func (a *API) consoleAccountQuotaSummary(w http.ResponseWriter, r *http.Request) {
	q, err := readConsoleQuery(r)
	if err != nil {
		sendError(w, AsError(err))
		return
	}
	reader, ok := a.Engine.Store.(accountQuotaSummaryReader)
	if !ok {
		sendError(w, Err(503, "account_summary_unavailable", "当前存储不支持账号额度汇总"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	data, err := reader.AccountQuotaSummary(ctx, q)
	if err != nil {
		if ae, ok := err.(*APIError); ok {
			sendError(w, ae)
		} else {
			sendError(w, Err(503, "account_summary_failed", "账号额度汇总失败，请刷新重试"))
		}
		return
	}
	sendJSON(w, 200, data)
}
