package core

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	tlsclient "github.com/bogdanfinn/tls-client"
	"github.com/google/uuid"
	"golang.org/x/net/html"
	"golang.org/x/sync/singleflight"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Native struct {
	credentialMu                                                                                              sync.Mutex
	credentialLocks                                                                                           map[string]*accountCredentialGate
	routes                                                                                                    *proxyRouter
	c                                                                                                         Config
	pool                                                                                                      *Pool
	store                                                                                                     Store
	http                                                                                                      tlsclient.HttpClient
	verify, downloads, validation                                                                             *limiter
	manualVerify, hotMaintenance, coldMaintenance, replenishment                                              *limiter
	pow                                                                                                       *limiter
	settings                                                                                                  *runtimeConfig
	flight                                                                                                    singleflight.Group
	tokenFlight                                                                                               singleflight.Group
	lifecycle                                                                                                 sync.Mutex
	closed                                                                                                    bool
	flights                                                                                                   sync.WaitGroup
	root                                                                                                      context.Context
	cancel                                                                                                    context.CancelFunc
	activeSSE, started, downloadActive, downloadWaiting, downloadBytes, verifyActive                          atomic.Int64
	validationActive, validationWaiting, manualVerifyActive                                                   atomic.Int64
	refreshSucceeded, refreshFailed, lastRefreshSuccess, lastRefreshFailure, persistenceFailures              atomic.Int64
	accountInfoRefreshActive, accessTokenRefreshActive, accessTokenRefreshSucceeded, accessTokenRefreshFailed atomic.Int64
	turnstileFailures                                                                                         atomic.Int64
	sseHardTimeouts, streamRecoveries                                                                         atomic.Int64
	stageMu                                                                                                   sync.Mutex
	stages                                                                                                    map[string]*stageHistogram
	refreshRuns                                                                                               *accountRefreshTracker
}
type stageHistogram struct {
	Count    int64
	Sum, Max float64
	Buckets  [12]int64
}

var stageBounds = [12]float64{1, 5, 10, 25, 50, 100, 250, 500, 1000, 5000, 30000, 1e12}

func NewNative(c Config, p *Pool, s Store) (*Native, error) {
	client, err := newTransport(c)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(c.ImageDir, 0700); err != nil {
		client.Close()
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	n := &Native{c: c, pool: p, store: s, http: client, routes: newProxyRouter(), validation: newLimiter(c.ValidationConcurrency), verify: newLimiter(c.VerifyConcurrency), manualVerify: newLimiter(c.VerifyConcurrency), hotMaintenance: newLimiter(c.VerifyConcurrency), coldMaintenance: newLimiter(c.VerifyConcurrency), replenishment: newLimiter(c.VerifyConcurrency), downloads: newLimiter(c.DownloadConcurrency), pow: newLimiter(c.powLimit()), root: ctx, cancel: cancel, stages: map[string]*stageHistogram{}, refreshRuns: newAccountRefreshTracker()}
	if store, ok := s.(accountRefreshRunStore); ok {
		loadCtx, loadCancel := context.WithTimeout(ctx, 3*time.Second)
		if runs, loadErr := store.ListLatestAccountRefreshRuns(loadCtx); loadErr == nil {
			for _, run := range n.refreshRuns.load(runs) {
				n.persistRefreshRun(run)
			}
		}
		loadCancel()
	}
	return n, nil
}
func (n *Native) Close() {
	n.lifecycle.Lock()
	if n.closed {
		n.lifecycle.Unlock()
		return
	}
	n.closed = true
	n.cancel()
	n.lifecycle.Unlock()
	// 按需校验由 singleflight 独立执行，必须在关闭传输和数据库前等它退出。
	n.flights.Wait()
	n.http.Close()
	if n.routes != nil {
		n.routes.close()
	}
}
func (n *Native) measure(stages map[string]float64, name string, start time.Time) {
	n.measureDuration(stages, name, time.Since(start))
}
func (n *Native) measureDuration(stages map[string]float64, name string, elapsed time.Duration) {
	ms := float64(elapsed.Microseconds()) / 1000
	stages[name] += ms
	n.stageMu.Lock()
	defer n.stageMu.Unlock()
	h := n.stages[name]
	if h == nil {
		h = &stageHistogram{}
		n.stages[name] = h
	}
	h.Count++
	h.Sum += ms
	h.Max = max(h.Max, ms)
	for i, b := range stageBounds {
		if ms <= b {
			h.Buckets[i]++
			break
		}
	}
}
func (n *Native) Snapshot() map[string]any {
	n.stageMu.Lock()
	hist := map[string]any{}
	for k, h := range n.stages {
		hist[k] = map[string]any{"count": h.Count, "mean_ms": h.Sum / float64(h.Count), "max_ms": h.Max, "histogram": h.Buckets, "bucket_upper_ms": stageBounds}
	}
	n.stageMu.Unlock()
	return map[string]any{"account_persistence_errors": n.persistenceFailures.Load(), "account_refresh_succeeded": n.refreshSucceeded.Load(), "account_refresh_failed": n.refreshFailed.Load(), "account_info_refresh_succeeded": n.refreshSucceeded.Load(), "account_info_refresh_failed": n.refreshFailed.Load(), "account_info_refresh_active": n.accountInfoRefreshActive.Load(), "access_token_refresh_succeeded": n.accessTokenRefreshSucceeded.Load(), "access_token_refresh_failed": n.accessTokenRefreshFailed.Load(), "access_token_refresh_active": n.accessTokenRefreshActive.Load(), "last_refresh_success_unix": n.lastRefreshSuccess.Load(), "last_refresh_failure_unix": n.lastRefreshFailure.Load(), "replenishment_active": n.replenishment.Used(), "replenishment_limit": n.replenishment.Limit(), "replenishment_waiting": n.replenishment.Waiting(), "pow_active": n.pow.Used(), "pow_waiting": n.pow.Waiting(), "pow_limit": n.pow.Limit(), "sse_hard_timeouts": n.sseHardTimeouts.Load(), "stream_timeout_recoveries": n.streamRecoveries.Load(), "turnstile_solver_failures": n.turnstileFailures.Load(), "generation_started": n.started.Load(), "sse_active": n.activeSSE.Load(), "verification_active": n.verifyActive.Load(), "verification_limit": n.verify.Limit(), "verification_waiting": n.verify.Waiting(), "manual_verification_active": n.manualVerifyActive.Load(), "manual_verification_limit": n.manualVerify.Limit(), "manual_verification_waiting": n.manualVerify.Waiting(), "hot_maintenance_active": n.hotMaintenance.Used(), "hot_maintenance_waiting": n.hotMaintenance.Waiting(), "hot_maintenance_limit": n.hotMaintenance.Limit(), "cold_maintenance_active": n.coldMaintenance.Used(), "cold_maintenance_waiting": n.coldMaintenance.Waiting(), "cold_maintenance_limit": n.coldMaintenance.Limit(), "download_active": n.downloadActive.Load(), "download_waiting": n.downloadWaiting.Load(), "download_limit": n.downloads.Limit(), "download_bytes": n.downloadBytes.Load(), "validation_active": n.validationActive.Load(), "validation_waiting": n.validationWaiting.Load(), "validation_limit": n.validation.Limit(), "stages": hist, "proxy_routes": n.routes.snapshot()}
}
func tokenExpiring(token string) bool {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return false
	}
	b, e := base64.RawURLEncoding.DecodeString(parts[1])
	if e != nil {
		return true
	}
	var claims map[string]any
	if json.Unmarshal(b, &claims) != nil {
		return true
	}
	exp, ok := claims["exp"].(float64)
	return !ok || time.Unix(int64(exp), 0).Before(time.Now().Add(5*time.Minute))
}
func (n *Native) ensureAccount(ctx context.Context, a Account) (Account, error) {
	fresh, err := n.checkAccount(ctx, a, false)
	if err == nil && fresh.Quota != nil && *fresh.Quota <= 0 {
		err = RetryError("account_quota_exhausted", "账号图片额度已耗尽")
		ae := AsError(err)
		ae.Penalty = 0
		ae.Cooldown = time.Minute
		if fresh.QuotaResetAt.After(time.Now()) {
			ae.Cooldown = time.Until(fresh.QuotaResetAt)
		}
	}
	return fresh, err
}

// ensureCodexAccount keeps Codex requests on the Codex authentication path.
// Web account metadata endpoints are not a prerequisite for Codex Responses and
// can reject a valid Codex-only account or add three extra upstream calls.
func (n *Native) ensureCodexAccount(ctx context.Context, a Account) (Account, error) {
	if current, ok := n.pool.Get(a.ID); ok {
		a = current
	}
	if !tokenExpiring(a.AccessToken) {
		return a, nil
	}
	if a.RefreshToken == "" {
		err := RetryError("account_token_expired", "账号 AT 已过期且没有 RT")
		err.Invalidate = true
		return a, err
	}
	return n.refreshAccessToken(context.WithValue(ctx, refreshSourceContextKey{}, "codex"), a)
}
func (n *Native) checkAccount(ctx context.Context, a Account, force bool) (Account, error) {
	gate, active := n.verify, &n.verifyActive
	if force {
		gate, active = n.manualVerify, &n.manualVerifyActive
	}
	lane := "foreground"
	if force {
		lane = "manual"
	}
	source := "on_demand"
	if force {
		source = "manual_quota"
	}
	return n.checkAccountWithGate(context.WithValue(ctx, refreshSourceContextKey{}, source), a, force, gate, active, lane)
}

func (n *Native) checkAccountWithGate(ctx context.Context, a Account, force bool, gate *limiter, active *atomic.Int64, lane string) (Account, error) {
	source := refreshSource(ctx)
	if source == "" {
		source = map[string]string{"hot": "hot_maintenance", "cold": "cold_maintenance", "replenish": "replenishment", "manual": "manual_quota"}[lane]
	}
	if current, ok := n.pool.Get(a.ID); ok {
		a = current
	}
	fresh := maxTime(a.VerifiedAt, a.SuccessAt)
	if !force && !tokenExpiring(a.AccessToken) && time.Since(fresh) < n.config(ctx).Freshness {
		return a, nil
	}
	ch := n.flight.DoChan(a.ID, func() (value any, flightErr error) {
		n.lifecycle.Lock()
		if n.closed {
			n.lifecycle.Unlock()
			return nil, context.Canceled
		}
		n.flights.Add(1)
		n.lifecycle.Unlock()
		defer n.flights.Done()
		defer func() {
			if flightErr != nil && n.root.Err() == nil {
				n.refreshFailed.Add(1)
				n.lastRefreshFailure.Store(time.Now().Unix())
				snapshot := n.pool.RecordRefreshFailure(a.ID, flightErr)
				if snapshot.ID != "" {
					persist, cancel := context.WithTimeout(n.root, 5*time.Second)
					defer cancel()
					if n.store.SaveAccount(persist, snapshot) != nil {
						n.persistenceFailures.Add(1)
					}
				}
			}
		}()
		a := a
		ctx, cancel := context.WithTimeout(context.WithValue(n.root, configKey{}, n.config(ctx)), 3*n.config(ctx).MetadataTimeout)
		defer cancel()
		if err := gate.Acquire(ctx); err != nil {
			return nil, err
		}
		defer gate.Release()
		if active != nil {
			active.Add(1)
			defer active.Add(-1)
		}
		if source == "on_demand" {
			n.refreshRuns.beginOnDemandItem(a.Hot)
		} else {
			dynamicTotal := source == "hot_maintenance" || source == "cold_maintenance" || source == "replenishment"
			n.refreshRuns.beginItem(source, dynamicTotal, a.Hot)
		}
		defer func() {
			message := ""
			if flightErr != nil {
				message = AsError(flightErr).Message
			}
			if run, ended := n.refreshRuns.finishItem(source, a.ID, a.Email, message); ended {
				n.persistRefreshRun(run)
			}
		}()
		if current, ok := n.pool.Get(a.ID); ok {
			a = current
		}
		if !force && !tokenExpiring(a.AccessToken) && time.Since(maxTime(a.VerifiedAt, a.SuccessAt)) < n.config(ctx).Freshness {
			return a, nil
		}
		n.accountInfoRefreshActive.Add(1)
		defer n.accountInfoRefreshActive.Add(-1)
		if tokenExpiring(a.AccessToken) {
			if a.RefreshToken == "" {
				e := RetryError("account_token_expired", "账号 AT 已过期且没有 RT")
				e.Invalidate = true
				return nil, e
			}
			var err error
			a, err = n.refreshAccessToken(context.WithValue(ctx, refreshSourceContextKey{}, source), a)
			if err != nil {
				return nil, err
			}
		}
		s := n.session(a)
		defer func() { s.close() }()
		me, err := n.accountMetadataJSON(ctx, &a, &s, "GET", "/backend-api/me", nil)
		if err != nil {
			return nil, err
		}
		a = applyAccountInfo(a, me)
		init, initErr := n.accountMetadataJSON(ctx, &a, &s, "POST", "/backend-api/conversation/init", map[string]any{"gizmo_id": nil, "requested_default_model": nil, "conversation_id": nil, "timezone_offset_min": -480})
		if initErr != nil {
			return nil, initErr
		}
		a = applyQuotaInfo(a, init)
		accountInfo, err := n.accountMetadataJSON(ctx, &a, &s, "GET", "/backend-api/accounts/check/v4-2023-04-27?timezone_offset_min=-480", nil)
		if err != nil {
			return nil, err
		}
		a = applyDefaultAccountInfo(a, accountInfo)
		a.VerifiedAt = time.Now()
		a.LastRefreshAt = a.VerifiedAt
		a.LastRefreshError = ""
		a.Status = "available"
		if a.Quota != nil && *a.Quota <= 0 {
			a.Status = "quota_exhausted"
		}
		a.NextRefreshAt = time.Time{}
		a.RefreshFailures = 0
		a = n.pool.UpdateCredentials(a)
		if a.ID == "" {
			return nil, Err(409, "account_removed", "账号已删除")
		}
		if err := n.store.SaveAccount(ctx, a); err != nil {
			return nil, Err(503, "account_persistence_failed", "保存账号校验信息失败")
		}
		n.refreshSucceeded.Add(1)
		n.lastRefreshSuccess.Store(time.Now().Unix())
		return a, nil
	})
	select {
	case <-ctx.Done():
		return a, ctx.Err()
	case r := <-ch:
		if r.Err != nil {
			return a, r.Err
		}
		return r.Val.(Account), nil
	}
}

func (n *Native) refreshAccessToken(ctx context.Context, account Account) (Account, error) {
	source := refreshSource(ctx)
	if current, ok := n.pool.Get(account.ID); ok {
		account = current
	}
	ch := n.tokenFlight.DoChan(account.ID, func() (any, error) {
		n.lifecycle.Lock()
		if n.closed {
			n.lifecycle.Unlock()
			return nil, context.Canceled
		}
		n.flights.Add(1)
		n.lifecycle.Unlock()
		defer n.flights.Done()
		n.accessTokenRefreshActive.Add(1)
		defer n.accessTokenRefreshActive.Add(-1)
		refreshCtx, cancel := context.WithTimeout(n.root, 3*n.config(ctx).MetadataTimeout)
		defer cancel()
		unlock, err := n.lockAccountCredentials(refreshCtx, account.ID)
		if err != nil {
			return nil, err
		}
		defer unlock()

		if current, ok := n.pool.Get(account.ID); ok {
			account = current
		}
		if account.RefreshToken == "" {
			n.accessTokenRefreshFailed.Add(1)
			n.refreshRuns.tokenResult(source, RetryError("refresh_token_missing", "账号没有 RT，无法刷新 AT"))
			return nil, RetryError("refresh_token_missing", "账号没有 RT，无法刷新 AT")
		}
		refreshed, err := n.refreshToken(refreshCtx, account)
		if err != nil {
			n.accessTokenRefreshFailed.Add(1)
			n.refreshRuns.tokenResult(source, err)
			refreshed = n.pool.UpdateCredentials(refreshed)
			if refreshed.ID != "" {
				if saveErr := n.store.SaveAccount(refreshCtx, refreshed); saveErr != nil {
					n.persistenceFailures.Add(1)
				}
			}
			return nil, err
		}
		refreshed = n.pool.UpdateCredentials(refreshed)
		if refreshed.ID == "" {
			return nil, Err(409, "account_removed", "账号已删除")
		}
		if err := n.store.SaveAccount(refreshCtx, refreshed); err != nil {
			n.accessTokenRefreshFailed.Add(1)
			n.refreshRuns.tokenResult(source, err)
			n.persistenceFailures.Add(1)
			return nil, Err(503, "token_persistence_failed", "更新账号令牌后持久化失败")
		}
		n.accessTokenRefreshSucceeded.Add(1)
		n.refreshRuns.tokenResult(source, nil)
		return refreshed, nil
	})
	select {
	case <-ctx.Done():
		return account, ctx.Err()
	case result := <-ch:
		if result.Err != nil {
			return account, result.Err
		}
		return result.Val.(Account), nil
	}
}

// accountMetadataJSON repairs one rejected access token with its refresh token, persists any
// rotated credentials, then retries the original metadata request exactly once.
func (n *Native) accountMetadataJSON(ctx context.Context, a *Account, s **session, method, path string, payload any) (map[string]any, error) {
	data, err := (*s).json(ctx, method, path, payload, nil)
	if AsError(err).Code != "account_token_invalid" {
		return data, err
	}
	(*s).close()

	refreshed, refreshErr := n.refreshAccessToken(ctx, *a)
	if refreshErr != nil {
		return nil, refreshErr
	}
	if refreshed.AccessToken == a.AccessToken {
		return nil, err
	}
	*a = refreshed
	*s = n.session(refreshed)
	return (*s).json(ctx, method, path, payload, nil)
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// Generate retries the current account once when the access token is rejected
// during the generation path. The outer engine still owns account switching;
// a failed refresh or a second rejection is returned unchanged for that logic.
func (n *Native) Generate(ctx context.Context, a Account, r Request, stages map[string]float64) ([]Artifact, error) {
	current := a
	for refreshAttempt := 0; ; refreshAttempt++ {
		images, err := n.generateOnce(ctx, current, r, stages)
		if err == nil {
			return images, nil
		}
		if AsError(err).Code != "account_token_invalid" || refreshAttempt >= 1 {
			return nil, err
		}
		refreshed, refreshErr := n.refreshAccessToken(ctx, current)
		if refreshErr != nil {
			return nil, refreshErr
		}
		if refreshed.AccessToken == current.AccessToken {
			return nil, err
		}
		current = refreshed
	}
}

func (n *Native) generateOnce(ctx context.Context, a Account, r Request, stages map[string]float64) ([]Artifact, error) {
	ctx = context.WithValue(ctx, configKey{}, n.config(ctx))
	if cfg := n.config(ctx); cfg.ImageResizeEnabled {
		if target, err := parseImageSize(r.Size); err == nil && target.Width > 0 {
			ctx = context.WithValue(ctx, imageResizeTargetKey{}, target)
		}
	}
	start := time.Now()
	var err error
	if normalizeAccountRoute(a.Route) == "codex" {
		a, err = n.ensureCodexAccount(ctx, a)
	} else {
		a, err = n.ensureAccount(ctx, a)
	}
	n.measure(stages, "账号校验", start)
	if err != nil {
		return nil, err
	}
	if normalizeAccountRoute(a.Route) == "codex" {
		return n.generateCodex(ctx, a, r, stages)
	}
	s := n.session(a)
	defer s.close()
	headers, err := s.requirements(ctx, stages)
	if err != nil {
		return nil, err
	}
	prompt := r.Prompt
	if r.Size != "" && r.Size != "auto" {
		if cfg := n.config(ctx); cfg.ImageResizeEnabled {
			target, err := parseImageSize(r.Size)
			if err == nil && target.Width > 0 {
				prompt += "\n保持图片宽高比例为 " + nearestImageRatio(target) + "。"
			}
		} else {
			prompt += "\n输出图片尺寸为 " + r.Size + "。"
		}
	}
	if r.Quality != "auto" {
		prompt += "\n输出图片质量为 " + r.Quality + "。"
	}
	content, attachments, err := s.editContent(ctx, r, prompt, stages)
	if err != nil {
		return nil, err
	}
	metadata := map[string]any{"developer_mode_connector_ids": []string{}, "selected_github_repos": []string{}, "selected_all_github_repos": false, "system_hints": []string{"picture_v2"}, "serialization_metadata": map[string]any{"custom_symbol_offsets": []int{}}}
	if len(attachments) > 0 {
		metadata["attachments"] = attachments
	}
	parent, message := uuid.NewString(), uuid.NewString()
	target := r.UpstreamModel
	if target == "" {
		target = n.config(ctx).UpstreamModel
	}
	payload := map[string]any{"action": "next", "fork_from_shared_post": false, "parent_message_id": parent, "model": target, "client_prepare_state": "success", "timezone_offset_min": -480, "timezone": "Asia/Shanghai", "conversation_mode": map[string]any{"kind": "primary_assistant"}, "system_hints": []string{"picture_v2"}, "partial_query": map[string]any{"id": message, "author": map[string]string{"role": "user"}, "content": content, "metadata": metadata}, "supports_buffering": true, "supported_encodings": []string{"v1"}, "client_contextual_info": map[string]string{"app_name": "chatgpt.com"}}
	applyImageParameters(payload, r.extraFields)
	start = time.Now()
	headers["X-Oai-Turn-Trace-Id"] = uuid.NewString()
	headers["X-Oai-Mcp-Form-Version"] = "2"
	conduit, err := s.prepareImage(ctx, payload, headers)
	n.measure(stages, "会话准备", start)
	if err != nil {
		return nil, err
	}
	if conduit != "" {
		headers["X-Conduit-Token"] = conduit
	} else {
		delete(headers, "X-Conduit-Token")
	}
	headers["Accept"] = "text/event-stream"
	delete(payload, "partial_query")
	payload["client_prepare_state"] = "sent"
	payload["enable_message_followups"] = true
	payload["paragen_cot_summary_display_override"] = "allow"
	payload["force_parallel_switch"] = "auto"
	payload["client_contextual_info"] = map[string]any{"is_dark_mode": false, "time_since_loaded": 1200, "page_height": 1072, "page_width": 1724, "pixel_ratio": 1.2, "screen_height": 1440, "screen_width": 2560, "app_name": "chatgpt.com"}
	payload["messages"] = []any{map[string]any{"id": message, "author": map[string]string{"role": "user"}, "create_time": float64(time.Now().UnixMilli()) / 1000, "content": content, "metadata": metadata}}
	start = time.Now()
	state, streamErr := s.stream(ctx, payload, headers)
	// 本地持有指针，流硬超时恢复预算后也不丢失当前尝试的诊断。
	if diagnostics, ok := ctx.Value(imageDiagnosticsKey{}).(*ImageDiagnostics); ok {
		diagnostics.Stream = state.Diagnostics
		defer func() { diagnostics.Poll = state.PollDiagnostics }()
	}
	n.measure(stages, "上游生成流", start)
	hardTimeout := errors.Is(streamErr, errSSEHardTimeout)
	if hardTimeout {
		n.sseHardTimeouts.Add(1)
		var first bool
		ctx, first = recoverStreamBudget(ctx)
		if first {
			n.streamRecoveries.Add(1)
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if state.Blocked {
		return nil, withRawResponse(Err(400, "content_policy_violation", contentPolicyMessage), state)
	}
	if len(state.Refs) == 0 {
		if state.ToolError != nil {
			return nil, withRawResponse(state.ToolError, state)
		}
		// HTTP 层的明确限流同样无需补查，直接交由账号池结算和切号。
		if streamErr != nil && AsError(streamErr).RateLimited {
			return nil, withRawResponse(streamErr, state)
		}
	}
	// 先补查原会话；只有实际生成流硬超时才豁免总预算，阶段时限与取消继续生效。
	if len(state.Refs) == 0 && state.ConversationID != "" {
		start = time.Now()
		err = s.poll(ctx, &state)
		n.measure(stages, "结果补查", start)
		if err != nil {
			// 生成流完整结束但仅返回文字时，补查无图后保留未出图类型和原文。
			// 已调用工具或流中断时结果仍可能在生成，不能误判为明确未出图。
			if streamErr == nil && !state.ToolInvoked && state.Text != "" && ctx.Err() == nil && AsError(err).Code == "image_result_uncertain" {
				return nil, withRawResponse(RetryError("no_image_generated", state.Text), state)
			}
			return nil, withRawResponse(err, state)
		}
	}
	if len(state.Refs) == 0 {
		if hardTimeout {
			return nil, uncertainImageResult("上游生成流硬超时，未取得可补查的图片结果")
		}
		if streamErr != nil {
			return nil, withRawResponse(streamErr, state)
		}
		message := state.Text
		if message == "" {
			message = "上游没有返回可用图片"
		}
		return nil, withRawResponse(RetryError("no_image_generated", message), state)
	}
	for _, ref := range state.Refs {
		path := "/backend-api/files/" + ref.ID + "/download"
		if ref.Sediment {
			if state.ConversationID == "" {
				continue
			}
			path = "/backend-api/conversation/" + state.ConversationID + "/attachment/" + ref.ID + "/download"
		}
		metadata, err := s.imageDownloadMetadata(ctx, path, stages)
		if err != nil {
			return nil, err
		}
		link := str(metadata["download_url"])
		if link == "" {
			link = str(metadata["url"])
		}
		if link == "" {
			continue
		}
		artifact, err := n.download(ctx, link, stages, s)
		if err != nil {
			return nil, err
		}
		return []Artifact{artifact}, nil
	}
	return nil, RetryError("image_url_missing", "上游图片缺少下载地址")
}

// 生成结果的文件可能晚于 SSE 图片标识就绪；仅对明确的 File not found
// 原地短重试。其它 404、鉴权、限流和代理错误仍保留原有结算与切号逻辑。
func (s *session) imageDownloadMetadata(ctx context.Context, path string, stages map[string]float64) (map[string]any, error) {
	parent := ctx
	c := s.n.config(ctx)
	// 解析请求与就绪等待分开记时，避免链路阶段重复累计等待时间。
	var requestDuration time.Duration
	defer func() { s.n.measureDuration(stages, "图片地址解析", requestDuration) }()
	ctx, cancel := context.WithTimeout(ctx, c.MetadataTimeout)
	defer cancel()
	for attempt := 0; ; attempt++ {
		if err := parent.Err(); err != nil {
			return nil, err
		}
		if ctx.Err() != nil {
			return nil, RetryError("upstream_metadata_timeout", "上游元数据请求超时")
		}
		requestStart := time.Now()
		data, raw, status, err := s.jsonWithStatus(ctx, "GET", path, nil, nil)
		requestDuration += time.Since(requestStart)
		if parent.Err() != nil {
			return nil, parent.Err()
		}
		if err == nil || status != 404 || attempt >= c.DownloadRetries {
			return data, err
		}
		var body map[string]any
		if json.Unmarshal(raw, &body) != nil || !strings.EqualFold(strings.TrimSpace(upstreamErrorText(body)), "File not found") || AsError(err).Code != "upstream_http_404" {
			return nil, err
		}
		// 等待不占用下载/解码名额，也不会额外创建线程。
		start := time.Now()
		timer := time.NewTimer(time.Duration(1<<min(attempt, 2)) * 250 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			s.n.measure(stages, "图片地址就绪等待", start)
			if parent.Err() != nil {
				return nil, parent.Err()
			}
			// 局部就绪预算耗尽时保留最后一次 404 及其原始响应。
			return nil, err
		case <-timer.C:
			s.n.measure(stages, "图片地址就绪等待", start)
		}
	}
}

func withRawResponse(err error, state streamState) error {
	apiErr := AsError(err)
	if len(apiErr.rawResponse) == 0 && state.RawResponse != "" {
		apiErr.rawResponse = []byte(state.RawResponse)
		apiErr.rawResponseTruncated = state.RawResponseTruncated
	}
	return apiErr
}
func (s *session) bootstrap(ctx context.Context) (string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, s.n.config(ctx).MetadataTimeout)
	defer cancel()
	resp, err := s.request(ctx, "GET", "/", nil, map[string]string{"Accept": "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8", "Sec-Fetch-Dest": "document", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Site": "none", "Sec-Fetch-User": "?1", "Upgrade-Insecure-Requests": "1"})
	if err != nil {
		if ae, ok := err.(*APIError); ok {
			return "", "", ae
		}
		return "", "", RetryError("bootstrap_failed", "访问上游首页失败")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", "", upstreamError(resp.StatusCode, nil)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20+1))
	if err != nil || len(raw) > 8<<20 {
		return "", "", RetryError("bootstrap_failed", "读取上游首页失败")
	}
	tokenizer := html.NewTokenizer(strings.NewReader(string(raw)))
	script, build := "https://chatgpt.com/backend-api/sentinel/sdk.js", ""
	for {
		tt := tokenizer.Next()
		if tt == html.ErrorToken {
			break
		}
		if tt != html.StartTagToken && tt != html.SelfClosingTagToken {
			continue
		}
		token := tokenizer.Token()
		for _, a := range token.Attr {
			if token.Data == "html" && a.Key == "data-build" {
				build = a.Val
			}
			if token.Data == "script" && a.Key == "src" {
				script = a.Val
			}
		}
	}
	return script, build, nil
}

var _ Generator = (*Native)(nil)
