package core

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// 管理列表使用数据库游标分页，仅选择页面需要的字段，不读取完整 AT/RT。
func (s *Postgres) ConsoleAccounts(ctx context.Context, q consoleQuery) (map[string]any, error) {
	if err := (accountCredentialFilter{q.CredentialsComplete}).validate(); err != nil {
		return nil, err
	}
	if q.Status != "" && q.Status != "enabled" && q.Status != "disabled" && q.Status != "rate_limited" && q.Status != "cooling" && q.Status != "available" {
		return nil, Err(400, "invalid_status", "无效的账号状态")
	}
	if q.Sort == "" {
		q.Sort = "id"
	}
	if q.Order == "" {
		q.Order = "asc"
	}
	sortExpr := map[string]string{"id": "id", "score": "COALESCE((data->>'score')::int,0)", "verified_at": "NULLIF(data->>'verified_at','')::timestamptz", "imported_at": "imported_at"}[q.Sort]
	if sortExpr == "" || (q.Sort == "id" && q.Order != "asc") || (q.Order != "asc" && q.Order != "desc") {
		return nil, Err(400, "invalid_sort", "账号排序条件无效")
	}
	var cursor accountListCursor
	if q.Cursor != "" {
		if err := decodeConsoleCursor(q.Cursor, &cursor); err != nil {
			return nil, err
		}
		if cursor.Sort != q.Sort || cursor.Order != q.Order || cursor.ID == "" {
			return nil, Err(400, "invalid_cursor", "分页游标与当前排序不匹配")
		}
	}
	args := []any{cursor.ID, q.Search, q.Status, q.Limit + 1, q.GroupID}
	importClause := accountImportSQL(accountImportRange{q.ImportedFrom, q.ImportedTo}, &args)
	routeArg, planArg := len(args)+1, len(args)+2
	args = append(args, q.Route, q.Plan)
	cursorClause := ""
	if cursor.ID != "" {
		cmp := ">"
		if q.Order == "desc" {
			cmp = "<"
		}
		if q.Sort == "id" {
			cursorClause = ""
		} else if cursor.Null {
			args = append(args, cursor.ID)
			cursorClause = fmt.Sprintf(" AND (%s IS NULL AND id %s $%d)", sortExpr, cmp, len(args))
		} else if q.Sort == "score" {
			args = append(args, cursor.Score, cursor.ID)
			cursorClause = fmt.Sprintf(" AND (%s IS NULL OR (%s IS NOT NULL AND (%s %s $%d OR (%s=$%d AND id %s $%d))))", sortExpr, sortExpr, sortExpr, cmp, len(args)-1, sortExpr, len(args)-1, cmp, len(args))
		} else {
			value, err := time.Parse(time.RFC3339Nano, cursor.Value)
			if err != nil {
				return nil, Err(400, "invalid_cursor", "分页游标无效")
			}
			args = append(args, value, cursor.ID)
			cursorClause = fmt.Sprintf(" AND (%s IS NULL OR (%s IS NOT NULL AND (%s %s $%d OR (%s=$%d AND id %s $%d))))", sortExpr, sortExpr, sortExpr, cmp, len(args)-1, sortExpr, len(args)-1, cmp, len(args))
		}
	}
	orderBy := " ORDER BY id ASC"
	if q.Sort == "score" {
		orderBy = " ORDER BY " + sortExpr + " " + q.Order + ",id " + q.Order
	}
	if q.Sort == "verified_at" || q.Sort == "imported_at" {
		orderBy = " ORDER BY (" + sortExpr + " IS NULL) ASC," + sortExpr + " " + q.Order + ",id " + q.Order
	}
	query := `SELECT id, COALESCE(data->>'email',''), COALESCE((data->>'score')::int,0), COALESCE(managed_enabled,(data->>'enabled')::boolean,false), right(COALESCE(data->>'access_token',''),6), COALESCE(data->>'refresh_token','')<>'', data->>'verified_at', data->>'success_at', data->>'available_at',jsonb_build_object('call_success_count',COALESCE((data->>'call_success_count')::bigint,0),'call_failure_count',COALESCE((data->>'call_failure_count')::bigint,0),'imported_at',imported_at,'hot',COALESCE((data->>'hot')::boolean,false),'quota',data->'quota','quota_reset_at',data->'quota_reset_at','rate_limited_until',data->'rate_limited_until','rate_limit_reason',data->'rate_limit_reason','rate_limit_source',data->'rate_limit_source','rate_limit_message',data->'rate_limit_message','status',data->'status','last_error_code',data->'last_error_code','last_refresh_at',data->'last_refresh_at','last_refresh_error',data->'last_refresh_error','next_refresh_at',data->'next_refresh_at','last_token_refresh_at',data->'last_token_refresh_at','last_token_refresh_error',data->'last_token_refresh_error','last_token_refresh_error_at',data->'last_token_refresh_error_at','route',COALESCE(NULLIF(data->>'route',''),'web'),'plan',COALESCE(data->>'plan',''),'group_id',group_id,'group_name',(SELECT name FROM core_account_groups WHERE id=group_id)) || ` + consoleAccountCredentialsSQL + ` FROM core_accounts WHERE ($1='' OR id>$1) AND ($2='' OR COALESCE(data->>'email','') ILIKE '%'||$2||'%' OR id ILIKE '%'||$2||'%')` + availabilitySQL("3") + accountGroupSQL(q.GroupID, "5") + importClause + fmt.Sprintf(` AND ($%d='' OR COALESCE(NULLIF(data->>'route',''),'web')=$%d) AND ($%d='' OR COALESCE(data->>'plan','')=$%d)`, routeArg, routeArg, planArg, planArg) + accountCredentialsSQL(q.CredentialsComplete) + cursorClause + orderBy + fmt.Sprintf(" LIMIT $%d", 4)
	if q.Sort != "id" {
		query = strings.Replace(query, "WHERE ($1='' OR id>$1) AND ", "WHERE ($1::text='' OR true) AND ", 1)
	}
	rows, err := s.db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []map[string]any{}
	next := ""
	lastCursor := accountListCursor{Sort: q.Sort, Order: q.Order}
	for rows.Next() {
		var id, email, tail string
		var score int
		var enabled, rt bool
		var verified, success, available *string
		var metadata []byte
		if err := rows.Scan(&id, &email, &score, &enabled, &tail, &rt, &verified, &success, &available, &metadata); err != nil {
			return nil, err
		}
		if len(items) == q.Limit {
			next = encodeConsoleCursor(lastCursor)
			break
		}
		item := map[string]any{"id": id, "email": email, "score": score, "enabled": enabled, "token_tail": tail, "has_refresh_token": rt, "verified_at": verified, "success_at": success, "available_at": available}
		var fields map[string]any
		if err := json.Unmarshal(metadata, &fields); err != nil {
			return nil, err
		}
		for k, v := range fields {
			item[k] = v
		}
		item["refresh_token_status"] = refreshTokenStatus(rt, consoleAccountTime(fields["last_token_refresh_at"]), str(fields["last_token_refresh_error"]), consoleAccountTime(fields["last_token_refresh_error_at"]))
		availability := accountAvailabilityFromFields(map[string]any{"enabled": enabled, "available_at": available, "rate_limited_until": fields["rate_limited_until"], "rate_limit_reason": fields["rate_limit_reason"], "rate_limit_source": fields["rate_limit_source"], "rate_limit_message": fields["rate_limit_message"], "quota": fields["quota"], "quota_reset_at": fields["quota_reset_at"], "last_error_code": fields["last_error_code"]}, time.Now())
		item["availability_status"] = availability.Status
		item["availability_reason"] = availability.Reason
		if !availability.RecoveryAt.IsZero() {
			item["recovery_at"] = availability.RecoveryAt
			item["recovery_precision"] = availability.RecoveryPrecision
		}
		items = append(items, item)
		lastCursor.ID = id
		switch q.Sort {
		case "id":
		case "score":
			lastCursor.Score = score
		case "verified_at":
			lastCursor.Null = verified == nil
			lastCursor.Value = ""
			if verified != nil {
				lastCursor.Value = *verified
			}
		case "imported_at":
			value, _ := fields["imported_at"].(string)
			lastCursor.Null = value == ""
			lastCursor.Value = value
		}
	}
	if rows.Err() != nil {
		return nil, rows.Err()
	}
	return map[string]any{"items": items, "next_cursor": next}, nil
}

type accountListCursor struct {
	ID    string `json:"id"`
	Sort  string `json:"sort"`
	Order string `json:"order"`
	Null  bool   `json:"null,omitempty"`
	Score int    `json:"score,omitempty"`
	Value string `json:"value,omitempty"`
}

type requestCursor struct {
	Created time.Time `json:"created"`
	ID      string    `json:"id"`
}

// 历史日志不依赖当前模型映射推断类型，也不读取原始请求/响应；搜索请求属于对话。
const consoleRequestKindSQL = `CASE
 WHEN request_kind IN ('text','search') THEN 'text'
 WHEN request_kind IN ('image','file','audio') THEN request_kind
 WHEN request_kind='' AND left(id,5)='chat_' THEN 'text'
 WHEN request_kind='' AND left(id,9)='filetask_' THEN 'file'
 WHEN request_kind='' AND (left(id,5)='task_' OR model='gpt-image-2' OR image_count>0) THEN 'image'
 ELSE 'unknown' END`

func (s *Postgres) ConsoleRequests(ctx context.Context, q consoleQuery) (map[string]any, error) {
	if q.Kind != "" && q.Kind != "image" && q.Kind != "file" && q.Kind != "text" && q.Kind != "audio" {
		return nil, Err(400, "invalid_request_kind", "无效的调用类型")
	}
	if q.Status != "" && q.Status != "succeeded" && q.Status != "failed" && q.Status != "safety_rejected" {
		return nil, Err(400, "invalid_status", "无效的日志状态")
	}
	cursor := requestCursor{Created: time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC), ID: ""}
	if q.Cursor != "" {
		if err := decodeConsoleCursor(q.Cursor, &cursor); err != nil {
			return nil, err
		}
		if cursor.ID == "" || cursor.Created.IsZero() {
			return nil, Err(400, "invalid_cursor", "分页游标无效")
		}
	}
	// 计数与列表共用筛选条件；总数不受分页游标影响，只在第一页统计。
	filter := `($1='' OR id ILIKE '%'||$1||'%' OR model ILIKE '%'||$1||'%' OR upstream_model ILIKE '%'||$1||'%') AND ($2='' OR status=$2) AND ($3='' OR is_async=($3='true')) AND ($4='' OR response_format=$4) AND ($5::timestamptz IS NULL OR created_at >= $5) AND ($6::timestamptz IS NULL OR created_at < $6) AND ($7='' OR api_key_id=$7) AND ($8='' OR (` + consoleRequestKindSQL + `)=$8)`
	args := []any{q.Search, q.Status, q.Async, q.Format, q.From, q.To, q.KeyID, q.Kind}
	var total int64
	if q.Cursor == "" {
		if err := s.db.QueryRow(ctx, `SELECT count(*) FROM core_requests WHERE `+filter, args...).Scan(&total); err != nil {
			return nil, err
		}
	}
	args = append(args, cursor.Created, cursor.ID, q.Limit+1)
	rows, err := s.db.Query(ctx, `SELECT id, created_at, model, is_async, response_format, status, duration_ms, started_at,finished_at,queue_ms,COALESCE(switch_count,(SELECT count(*) FROM jsonb_array_elements(CASE WHEN jsonb_typeof(attempts)='array' THEN attempts ELSE '[]'::jsonb END) WITH ORDINALITY AS a(item, ord) WHERE COALESCE(item->>'code','')<>'' AND ord < CASE WHEN jsonb_typeof(attempts)='array' THEN jsonb_array_length(attempts) ELSE 0 END)),api_key_id,api_key_name,upstream_model,`+consoleRequestKindSQL+`,image_resized FROM core_requests WHERE `+filter+` AND (created_at,id)<($9,$10) ORDER BY created_at DESC,id DESC LIMIT $11`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []map[string]any{}
	next := ""
	var last requestCursor
	for rows.Next() {
		var id, model, upstreamModel, kind, format, status, keyID, keyName string
		var created time.Time
		var async bool
		var duration int64
		var started, finished *time.Time
		var queue *int64
		var switches int
		var resized *bool
		if err := rows.Scan(&id, &created, &model, &async, &format, &status, &duration, &started, &finished, &queue, &switches, &keyID, &keyName, &upstreamModel, &kind, &resized); err != nil {
			return nil, err
		}
		if len(items) == q.Limit {
			next = encodeConsoleCursor(last)
			break
		}
		items = append(items, map[string]any{"id": id, "created_at": created, "model": model, "upstream_model": upstreamModel, "request_kind": kind, "is_async": async, "response_format": format, "status": status, "duration_ms": duration, "started_at": started, "finished_at": finished, "queue_ms": queue, "switch_count": switches, "image_resized": resized, "api_key_id": keyID, "api_key_name": keyName})
		last = requestCursor{Created: created, ID: id}
	}
	if rows.Err() != nil {
		return nil, rows.Err()
	}
	result := map[string]any{"items": items, "next_cursor": next}
	if q.Cursor == "" {
		result["total"] = total
	}
	return result, nil
}
func (s *Postgres) ConsoleRequest(ctx context.Context, id string) (map[string]any, error) {
	var upstreamModel, kind string
	var reqID, model, format, status, keyID, keyName string
	var created time.Time
	var async bool
	var duration int64
	var attempts, errorBytes, inputDownloads []byte
	var started, finished *time.Time
	var queue *int64
	err := s.db.QueryRow(ctx, `SELECT id,created_at,model,is_async,response_format,status,duration_ms,attempts,error,started_at,finished_at,queue_ms,api_key_id,api_key_name,upstream_model,`+consoleRequestKindSQL+`,input_downloads FROM core_requests WHERE id=$1`, id).Scan(&reqID, &created, &model, &async, &format, &status, &duration, &attempts, &errorBytes, &started, &finished, &queue, &keyID, &keyName, &upstreamModel, &kind, &inputDownloads)
	if err != nil {
		return nil, err
	}
	var downloads []InputDownloadDiagnostics
	if len(inputDownloads) > 0 {
		if err = json.Unmarshal(inputDownloads, &downloads); err != nil {
			return nil, err
		}
	}
	var aa []Attempt
	var ae *APIError
	if err = json.Unmarshal(attempts, &aa); err != nil {
		return nil, err
	}
	if len(errorBytes) > 0 {
		if err = json.Unmarshal(errorBytes, &ae); err != nil {
			return nil, err
		}
	}
	return map[string]any{"id": reqID, "created_at": created, "model": model, "upstream_model": upstreamModel, "request_kind": kind, "is_async": async, "response_format": format, "status": status, "duration_ms": duration, "attempts": aa, "input_downloads": downloads, "image_resized": imageResizeSummary(aa), "error": ae, "started_at": started, "finished_at": finished, "queue_ms": queue, "api_key_id": keyID, "api_key_name": keyName}, nil
}
