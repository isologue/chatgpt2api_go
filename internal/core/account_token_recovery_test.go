package core

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func tokenWithExpiryForRecovery(exp time.Time) string {
	raw, _ := json.Marshal(map[string]any{"exp": exp.Unix()})
	return "fixture." + base64.RawURLEncoding.EncodeToString(raw) + ".fixture"
}

func TestTokenExpiredRequiresActualKnownExpiry(t *testing.T) {
	for _, tc := range []struct {
		name, token string
		expired     bool
	}{
		{"expired", tokenWithExpiryForRecovery(time.Now().Add(-time.Minute)), true},
		{"near-expiry", tokenWithExpiryForRecovery(time.Now().Add(2 * time.Minute)), false},
		{"valid", tokenWithExpiryForRecovery(time.Now().Add(time.Hour)), false},
		{"opaque", "opaque-at", false},
		{"empty", "", false},
		{"malformed", "fixture.!.fixture", false},
		{"missing-exp", "fixture." + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"fixture"}`)) + ".fixture", false},
		{"invalid-exp", "fixture." + base64.RawURLEncoding.EncodeToString([]byte(`{"exp":"unknown"}`)) + ".fixture", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tokenExpired(tc.token); got != tc.expired {
				t.Fatalf("tokenExpired=%v want=%v", got, tc.expired)
			}
		})
	}
}

func TestATOnlyMetadataRejectionStopsSchedulingAndKeepsOriginalError(t *testing.T) {
	for _, rejectedPath := range []string{"/backend-api/me", "/backend-api/conversation/init", "/backend-api/accounts/check/v4-2023-04-27"} {
		t.Run(rejectedPath, func(t *testing.T) {
			c := testConfig(t)
			var oauthCalls, rejections atomic.Int64
			const raw = `{"error":{"code":"token_invalidated","message":"AT was explicitly revoked"},"request_id":"original-at-error"}`
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/oauth/token" {
					oauthCalls.Add(1)
					sendJSON(w, 500, map[string]any{})
					return
				}
				if r.URL.Path == rejectedPath {
					rejections.Add(1)
					w.WriteHeader(401)
					fmt.Fprint(w, raw)
					return
				}
				sendJSON(w, 200, map[string]any{"limits_progress": []any{map[string]any{"feature_name": "image_gen", "remaining": 5}}})
			}))
			defer server.Close()
			c.UpstreamURL, c.OAuthURL = server.URL, server.URL+"/oauth/token"
			a := testAccounts(1)[0]
			a.VerifiedAt, a.SuccessAt = time.Time{}, time.Time{}
			p, store := NewPool([]Account{a}, 1), newMemoryStore()
			n, err := NewNative(c, p, store)
			if err != nil {
				t.Fatal(err)
			}
			defer n.Close()
			_, err = n.checkAccount(context.Background(), a, true)
			ae := AsError(err)
			if err == nil || ae.Code != "account_token_invalid" || !ae.Invalidate || !ae.Retry || !strings.Contains(ae.Message, "没有 RT") || string(ae.rawResponse) != raw {
				t.Fatalf("AT rejection was lost: %#v", ae)
			}
			current, _ := p.Get(a.ID)
			if current.Enabled || current.LastRefreshError != "account_token_invalid" || accountAvailabilityFor(current, time.Now().Add(24*time.Hour)).Status != "disabled" {
				t.Fatal("terminal rejection still cooling or becomes available later", current.LastRefreshError)
			}
			for _, lane := range []string{"hot", "cold", "replenish"} {
				if maintenanceDue(current, c, lane, time.Now().Add(7*24*time.Hour)) {
					t.Fatal("disabled account scheduled for automatic maintenance", lane)
				}
			}
			if _, ok := p.Acquire(nil); ok {
				t.Fatal("disabled account selected for images")
			}
			if _, ok := p.AcquireText(nil, false); ok {
				t.Fatal("disabled account selected for text/audio")
			}
			stored, _ := store.LoadAccounts(context.Background())
			if len(stored) != 1 || stored[0].Enabled || stored[0].LastErrorCode != ae.Code {
				t.Fatal("disabled state was not persisted")
			}
			if oauthCalls.Load() != 0 || rejections.Load() != 1 {
				t.Fatal("unnecessary refresh or repeated rejected AT", oauthCalls.Load(), rejections.Load())
			}
		})
	}
}

func TestATOnlyNearExpiryAndUnknownExpiryStillReachUpstream(t *testing.T) {
	for _, token := range []string{tokenWithExpiryForRecovery(time.Now().Add(2 * time.Minute)), "opaque-at", "fixture.!.fixture", "fixture." + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"fixture"}`)) + ".fixture"} {
		t.Run(fmt.Sprintf("token-%d-%v", len(token), tokenExpiring(token)), func(t *testing.T) {
			m := newMockUpstream(t)
			a := testAccounts(1)[0]
			a.AccessToken, a.VerifiedAt = token, time.Time{}
			n, pool, _ := newNativeTest(t, m, testConfig(t), []Account{a})
			got, err := n.checkAccount(context.Background(), a, true)
			if err != nil || !got.Enabled || got.AccessToken != token || got.VerifiedAt.IsZero() {
				t.Fatal("AT-only account prematurely rejected", err)
			}
			if m.me.Load() != 1 || m.oauth.Load() != 0 {
				t.Fatal("AT-only check did not use AT directly", m.me.Load(), m.oauth.Load())
			}
			for _, route := range []string{"web", "codex"} {
				pool.UpdateRouting(a.ID, route, "free")
				images, err := n.ensureCodexAccount(context.Background(), a)
				if err != nil || images.AccessToken != token {
					t.Fatal("Codex guard rejected usable/unknown-expiry AT", err)
				}
			}
		})
	}
}

func TestATOnlyActuallyExpiredIsDisabledOnWebAndCodex(t *testing.T) {
	for _, route := range []string{"web", "codex"} {
		t.Run(route, func(t *testing.T) {
			m := newMockUpstream(t)
			a := testAccounts(1)[0]
			a.AccessToken = tokenWithExpiryForRecovery(time.Now().Add(-time.Minute))
			a.Route = route
			n, pool, store := newNativeTest(t, m, testConfig(t), []Account{a})
			e := NewEngine(n.c, pool, store, n)
			defer e.Close()
			_, attempts, ae := e.generate(context.Background(), Request{Prompt: "fixture", N: 1})
			if ae == nil || ae.Code != "account_token_expired" || !ae.Invalidate || len(attempts) != 1 {
				t.Fatal("expired AT-only path not terminal", ae, len(attempts))
			}
			current, _ := pool.Get(a.ID)
			if current.Enabled || accountAvailabilityFor(current, time.Now()).Status != "disabled" || m.me.Load() != 0 || m.oauth.Load() != 0 || m.starts.Load() != 0 {
				t.Fatal("expired account stayed available or performed upstream requests")
			}
		})
	}
}

func TestATOnlyGeneration401KeepsRawErrorAndStopsAccount(t *testing.T) {
	for _, route := range []string{"web", "codex"} {
		t.Run(route, func(t *testing.T) {
			c := testConfig(t)
			a := testAccounts(1)[0]
			a.Route = route
			m := newMockUpstream(t)
			m.mode.Store("generation_401")
			var codexCalls atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/backend-api/codex/responses" {
					codexCalls.Add(1)
					w.WriteHeader(401)
					fmt.Fprint(w, `{"error":{"code":"token_invalidated"},"request_id":"codex-original-error"}`)
					return
				}
				m.handle(w, r)
			}))
			defer server.Close()
			c.UpstreamURL, c.OAuthURL = server.URL, server.URL+"/oauth/token"
			pool, store := NewPool([]Account{a}, 1), newMemoryStore()
			n, err := NewNative(c, pool, store)
			if err != nil {
				t.Fatal(err)
			}
			defer n.Close()
			e := NewEngine(c, pool, store, n)
			defer e.Close()
			_, attempts, ae := e.generate(context.Background(), Request{Prompt: "fixture", N: 1, Quality: "auto"})
			if ae == nil || ae.Code != "account_token_invalid" || !ae.Invalidate || len(attempts) != 1 || attempts[0].RawResponse == "" || !strings.Contains(attempts[0].RawResponse, "token_") {
				t.Fatal("generation lost original rejection", ae, attempts)
			}
			if strings.Count(ae.Message, "没有 RT") != 1 || attempts[0].Code != "account_token_invalid" {
				t.Fatal("missing/duplicated reason or wrong attempt code", ae)
			}
			current, _ := pool.Get(a.ID)
			if current.Enabled || m.oauth.Load() != 0 || m.starts.Load()+codexCalls.Load() != 1 {
				t.Fatal("generation kept retrying disabled AT-only account")
			}
		})
	}
}

func TestManualRefreshMissingRTDoesNotAlterAccount(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		t.Run(fmt.Sprint(enabled), func(t *testing.T) {
			m := newMockUpstream(t)
			a := testAccounts(1)[0]
			a.Enabled = enabled
			n, pool, _ := newNativeTest(t, m, testConfig(t), []Account{a})
			before, _ := pool.Get(a.ID)
			ctx := context.WithValue(context.Background(), refreshSourceContextKey{}, "manual_at")
			_, err := n.refreshAccessToken(ctx, a)
			ae := AsError(err)
			if err == nil || ae.Code != "refresh_token_missing" || ae.Status != 400 || ae.Retry || ae.Invalidate || ae.Penalty != 0 || ae.Cooldown != 0 {
				t.Fatal("manual missing RT error should be non-terminal and neutral", ae)
			}
			after, _ := pool.Get(a.ID)
			beforeJSON, _ := json.Marshal(before)
			afterJSON, _ := json.Marshal(after)
			if string(beforeJSON) != string(afterJSON) || m.oauth.Load() != 0 || m.me.Load() != 0 {
				t.Fatal("manual refresh changed account state or called upstream")
			}
		})
	}
}

func TestRejectedATRecoveryPreservesErrorAndUsesAlreadyRotatedToken(t *testing.T) {
	m := newMockUpstream(t)
	a := testAccounts(1)[0]
	n, pool, _ := newNativeTest(t, m, testConfig(t), []Account{a})
	original := upstreamError(401, []byte(`{"error":{"code":"token_invalidated"},"trace":"original"}`))
	original.rawResponseTruncated = true
	_, err := n.recoverRejectedAccessToken(context.Background(), a, original)
	ae := AsError(err)
	if ae.Code != original.Code || !ae.Invalidate || string(ae.rawResponse) != string(original.rawResponse) || !ae.rawResponseTruncated || strings.Contains(original.Message, "没有 RT") {
		t.Fatal("recovery lost evidence or mutated shared error", ae)
	}
	_, repeated := n.recoverRejectedAccessToken(context.Background(), a, ae)
	if strings.Count(AsError(repeated).Message, "没有 RT") != 1 {
		t.Fatal("nested metadata/generation handling repeated explanation")
	}
	rotated := a
	rotated.AccessToken = "already-rotated-at"
	pool.UpdateCredentials(rotated)
	got, err := n.recoverRejectedAccessToken(context.Background(), a, original)
	if err != nil || got.AccessToken != rotated.AccessToken || m.oauth.Load() != 0 {
		t.Fatal("stale rejection rejected newly installed token", err)
	}
}

func TestATOnlyTransientMetadataErrorsDoNotDisable(t *testing.T) {
	for _, status := range []int{403, 429, 500} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var calls atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(status)
				fmt.Fprint(w, `{"error":"temporary upstream failure"}`)
			}))
			defer server.Close()
			c := testConfig(t)
			c.UpstreamURL, c.OAuthURL = server.URL, server.URL+"/oauth/token"
			a := testAccounts(1)[0]
			pool := NewPool([]Account{a}, 1)
			n, err := NewNative(c, pool, newMemoryStore())
			if err != nil {
				t.Fatal(err)
			}
			defer n.Close()
			_, err = n.checkAccount(context.Background(), a, true)
			current, _ := pool.Get(a.ID)
			if err == nil || AsError(err).Invalidate || AsError(err).Code == "refresh_token_missing" || !current.Enabled || calls.Load() != 1 {
				t.Fatal("transient metadata failure disabled AT-only account", err)
			}
		})
	}
}

func TestATOnlyNearExpiryGeneratesOnBothRoutes(t *testing.T) {
	for _, route := range []string{"web", "codex"} {
		t.Run(route, func(t *testing.T) {
			m := newMockUpstream(t)
			a := testAccounts(1)[0]
			a.Route = route
			a.AccessToken = tokenWithExpiryForRecovery(time.Now().Add(2 * time.Minute))
			var codexCalls atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/backend-api/codex/responses" {
					codexCalls.Add(1)
					if r.Header.Get("Authorization") != "Bearer "+a.AccessToken {
						t.Error("original near-expiry AT was not used")
					}
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprintf(w, "data: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"image_generation_call\",\"result\":\"%s\"}}\n\ndata: [DONE]\n\n", base64.StdEncoding.EncodeToString(tinyPNG()))
					return
				}
				m.handle(w, r)
			}))
			defer server.Close()
			c := testConfig(t)
			c.UpstreamURL, c.OAuthURL = server.URL, server.URL+"/oauth/token"
			pool, store := NewPool([]Account{a}, 1), newMemoryStore()
			n, err := NewNative(c, pool, store)
			if err != nil {
				t.Fatal(err)
			}
			defer n.Close()
			e := NewEngine(c, pool, store, n)
			defer e.Close()
			result, attempts, ae := e.generate(context.Background(), Request{Prompt: "fixture", N: 1, Quality: "auto"})
			if ae != nil || result == nil || len(result.Images) != 1 || len(attempts) != 1 {
				t.Fatal("near-expiry AT-only generation failed", ae)
			}
			current, _ := pool.Get(a.ID)
			if !current.Enabled || current.AccessToken != a.AccessToken || m.oauth.Load() != 0 || m.starts.Load()+codexCalls.Load() != 1 {
				t.Fatal("near-expiry AT was disabled or incorrectly refreshed")
			}
		})
	}
}

func TestPostgresATOnlyDisabledPersistenceAndManualRefreshIsolation(t *testing.T) {
	pg := featureDB(t)
	ctx := context.Background()
	accounts := testAccounts(3)
	accounts[0].VerifiedAt = time.Time{}
	accounts[1].Route = "codex"
	accounts[1].AccessToken = tokenWithExpiryForRecovery(time.Now().Add(-time.Hour))
	accounts[2].AccessToken = tokenWithExpiryForRecovery(time.Now().Add(2 * time.Minute))
	accounts, err := pg.InsertManagedAccounts(ctx, accounts)
	if err != nil || len(accounts) != 3 {
		t.Fatal("fixture import failed", err)
	}
	// 手动启用不能永久盖过随后确认的令牌失效；启用操作会移除手动停用覆盖。
	if err := pg.SetAccountEnabled(ctx, accounts[0].ID, true); err != nil {
		t.Fatal(err)
	}
	loaded, err := pg.LoadAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var upstreamCalls atomic.Int64
	const original = `{"error":{"code":"token_invalidated","message":"explicitly revoked"},"trace_id":"preserved-at-trace"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		w.WriteHeader(401)
		fmt.Fprint(w, original)
	}))
	defer server.Close()
	c := testConfig(t)
	c.UpstreamURL, c.OAuthURL = server.URL, server.URL+"/oauth/token"
	pool := NewPool(loaded, 1)
	n, err := NewNative(c, pool, pg)
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	e := NewEngine(c, pool, pg, n)
	defer e.Close()
	h := NewHandler(e)
	for i, code := range []string{"account_token_invalid", "account_token_expired"} {
		w := requestJSON(t, h, "POST", "/admin/accounts/"+accounts[i].ID+"/test/image", `{"prompt":"fixture"}`, c.AdminKey)
		if w.Code != 502 || !strings.Contains(w.Body.String(), code) {
			t.Fatal("terminal failure not propagated", w.Code, w.Body.String())
		}
		var attempts []Attempt
		var raw []byte
		if err := pg.db.QueryRow(ctx, "SELECT attempts FROM core_requests WHERE id=$1", w.Header().Get("X-Request-ID")).Scan(&raw); err != nil || json.Unmarshal(raw, &attempts) != nil {
			t.Fatal("missing persisted attempt", err)
		}
		if len(attempts) != 1 || attempts[0].Code != code || (i == 0 && attempts[0].RawResponse != original) {
			t.Fatal("persisted attempt lost original classification/evidence", string(raw))
		}
	}
	// 手动刷新 AT 无 RT，只记录管理任务失败，不改变现有 AT 的调度状态。
	before, _ := pool.Get(accounts[2].ID)
	w := requestJSON(t, h, "POST", "/admin/accounts/refresh-token", string(compactJSON(map[string]any{"ids": []string{accounts[2].ID}})), c.AdminKey)
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	var job adminJob
	if json.Unmarshal(w.Body.Bytes(), &job) != nil {
		t.Fatal("invalid management job response")
	}
	job = waitImportJob(t, pg, job.ID, 5*time.Second)
	if job.Failed != 1 || job.Succeeded != 0 || len(job.Errors) != 1 || !strings.Contains(job.Errors[0].Message, "不代表现有 AT 无效") {
		t.Fatal("manual missing RT not clearly reported", job)
	}
	after, _ := pool.Get(accounts[2].ID)
	if string(compactJSON(before)) != string(compactJSON(after)) {
		t.Fatal("manual refresh changed account state")
	}
	reloaded, err := pg.LoadAccounts(ctx)
	if err != nil || len(reloaded) != 3 {
		t.Fatal("reload failed", err)
	}
	restarted := NewPool(reloaded, 1)
	for i := range 3 {
		current, _ := restarted.Get(accounts[i].ID)
		if current.Enabled != (i == 2) {
			t.Fatal("restart restored invalid credentials or disabled valid AT", i)
		}
	}
	if upstreamCalls.Load() != 1 {
		t.Fatal("unnecessary remote refresh/retry", upstreamCalls.Load())
	}
}
