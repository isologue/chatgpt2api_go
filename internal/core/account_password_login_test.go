package core

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestPasswordLoginTOTP(t *testing.T) {
	secret := "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	for _, v := range []struct {
		at   int64
		code string
	}{{59, "287082"}, {1111111109, "081804"}, {1111111111, "050471"}, {1234567890, "005924"}, {2000000000, "279037"}, {20000000000, "353130"}} {
		got, err := loginTOTP(secret, time.Unix(v.at, 0))
		if err != nil || got != v.code {
			t.Fatalf("RFC TOTP at %d: %s %v", v.at, got, err)
		}
	}
	for _, v := range []struct{ secret, route, code string }{
		{"123456", "codex", "invalid_totp_secret"},
		{"otpauth://hotp/test?secret=" + secret, "codex", "invalid_totp_secret"},
		{"otpauth://totp/test?secret=" + secret + "&digits=8", "codex", "invalid_totp_secret"},
		{"otpauth://totp/test?secret=" + secret + "&algorithm=SHA256", "codex", "invalid_totp_secret"},
		{secret, "invalid-route", "password_login_route_unsupported"},
	} {
		in := passwordLoginInput{Email: "user@example.invalid", Password: " password ", TOTPSecret: v.secret, Route: v.route}
		if err := normalizePasswordLogin(&in); AsError(err).Code != v.code {
			t.Fatal("invalid credentials accepted", v, err)
		}
	}
	in := passwordLoginInput{Email: " USER@example.invalid ", Password: " password ", TOTPSecret: "otpauth://totp/test?secret=" + strings.ToLower(secret)}
	if err := normalizePasswordLogin(&in); err != nil || in.Password != " password " || in.Email != "user@example.invalid" || in.Route != "codex" || in.TOTPSecret != secret {
		t.Fatal("normalization changed password or lost TOTP", err)
	}
}
func TestPasswordLoginProtocol(t *testing.T) {
	for _, route := range []string{"codex", "web"} {
		for _, mode := range []string{"success", "no-mfa", "email-otp", "phone", "wrong-password", "bad-state", "off-origin", "missing-rt", "missing-totp", "missing-at", "email-mismatch", "client-mismatch", "consent"} {
			t.Run(route+"/"+mode, func(t *testing.T) {
				manager := newAccountOAuthManager()
				provider := manager.providers[route]
				authorizePath, tokenPath := "/oauth/authorize", "/oauth/token"
				if route == "web" {
					authorizePath, tokenPath = "/api/accounts/authorize", "/api/accounts/oauth/token"
				}
				var session *accountOAuthSession
				var sessionDeviceID string
				var calls []string
				var mu sync.Mutex
				in := passwordLoginInput{Email: "user@example.invalid", Password: " password ", TOTPSecret: "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ", Route: route, GroupID: "ungrouped", SourceRecord: compactJSON(map[string]any{"format": "password_txt", "raw_line": "fixture-row", "extra_columns": []string{"opaque-value"}})}
				if mode == "missing-totp" {
					in.TOTPSecret = ""
				}
				callback := func() string {
					state := session.State
					if mode == "bad-state" {
						state = "wrong-state"
					}
					return provider.RedirectURI + "?code=login-code&state=" + state
				}
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					calls = append(calls, r.URL.Path)
					mu.Unlock()
					if r.Header.Get("Authorization") != "" {
						t.Error("application credential leaked to login service")
					}
					switch r.URL.Path {
					case "/oauth/authorize", "/api/accounts/authorize":
						if r.URL.Path != authorizePath || r.URL.Query().Get("client_id") != provider.ClientID || r.URL.Query().Get("redirect_uri") != provider.RedirectURI {
							t.Error("wrong route authorization request")
						}
						if route == "web" && (r.URL.Query().Get("audience") != "https://api.openai.com/v1" || r.URL.Query().Get("auth0Client") != accountOAuthWebAuth0Client || r.URL.Query().Get("device_id") != sessionDeviceID) {
							t.Error("missing Web OAuth parameters")
						}
						http.SetCookie(w, &http.Cookie{Name: "login_fixture", Value: "fixed-session", Path: "/"})
						http.Redirect(w, r, "/log-in", 302)
					case "/log-in":
						w.Write([]byte("login page"))
					case "/api/accounts/authorize/continue":
						if cookie, err := r.Cookie("login_fixture"); err != nil || cookie.Value != "fixed-session" {
							t.Error("login cookie was not reused")
						}
						if r.Header.Get("openai-sentinel-token") != "sentinel-fixture" || r.Header.Get("openai-sentinel-so-token") != "so-fixture" {
							t.Error("Sentinel fields missing")
						}
						var fields map[string]any
						json.NewDecoder(r.Body).Decode(&fields)
						if str(obj(fields["username"])["value"]) != in.Email || (route == "codex" && str(fields["screen_hint"]) != "login") || (route == "web" && fields["screen_hint"] != nil) {
							t.Error("wrong login request")
						}
						if mode == "email-otp" {
							sendJSON(w, 200, map[string]any{"page": map[string]any{"type": "email_otp_verification"}, "continue_url": "/email-verification"})
							return
						}
						if mode == "phone" {
							sendJSON(w, 200, map[string]any{"continue_url": "/phone-verification"})
							return
						}
						sendJSON(w, 200, map[string]any{"page": map[string]any{"type": "login_password"}, "continue_url": "/log-in/password"})
					case "/api/accounts/password/verify":
						var fields map[string]any
						json.NewDecoder(r.Body).Decode(&fields)
						if str(fields["password"]) != in.Password {
							t.Error("password whitespace was changed")
						}
						if mode == "wrong-password" {
							sendJSON(w, 401, map[string]any{"error": map[string]any{"code": "invalid_password", "message": "secret-raw-error"}})
							return
						}
						if mode == "consent" {
							cookie := base64.RawURLEncoding.EncodeToString(compactJSON(map[string]any{"workspaces": []any{map[string]any{"id": "test-workspace"}}}))
							http.SetCookie(w, &http.Cookie{Name: "oai-client-auth-session", Value: cookie, Path: "/"})
							sendJSON(w, 200, map[string]any{"continue_url": "/sign-in-with-chatgpt/" + route + "/consent"})
							return
						}
						if mode == "no-mfa" {
							sendJSON(w, 200, map[string]any{"continue_url": callback()})
							return
						}
						if mode == "off-origin" {
							sendJSON(w, 200, map[string]any{"continue_url": "https://untrusted.invalid/steal?code=secret"})
							return
						}
						sendJSON(w, 200, map[string]any{"page": map[string]any{"type": "mfa_challenge"}, "continue_url": "/mfa-challenge/test-mfa-id"})
					case "/api/accounts/mfa/verify":
						var fields map[string]any
						json.NewDecoder(r.Body).Decode(&fields)
						code, _ := loginTOTP(in.TOTPSecret, time.Now())
						previous, _ := loginTOTP(in.TOTPSecret, time.Now().Add(-30*time.Second))
						if str(fields["id"]) != "test-mfa-id" || str(fields["type"]) != "totp" || (str(fields["code"]) != code && str(fields["code"]) != previous) {
							t.Error("invalid MFA request")
						}
						sendJSON(w, 200, map[string]any{"continue_url": callback()})
					case "/sign-in-with-chatgpt/web/consent", "/sign-in-with-chatgpt/codex/consent":
						w.Write([]byte("consent page"))
					case "/api/accounts/workspace/select":
						var fields map[string]string
						json.NewDecoder(r.Body).Decode(&fields)
						if fields["workspace_id"] != "test-workspace" {
							t.Error("wrong workspace")
						}
						sendJSON(w, 200, map[string]any{"data": map[string]any{"orgs": []any{map[string]any{"id": "test-org", "projects": []any{map[string]any{"id": "test-project"}}}}}})
					case "/api/accounts/organization/select":
						var fields map[string]string
						json.NewDecoder(r.Body).Decode(&fields)
						if fields["org_id"] != "test-org" || fields["project_id"] != "test-project" {
							t.Error("wrong organization/project")
						}
						sendJSON(w, 200, map[string]any{"continue_url": callback()})
					case "/refresh":
						if err := r.ParseForm(); err != nil {
							t.Error(err)
						}
						if r.Form.Get("client_id") != provider.ClientID || r.Form.Get("refresh_token") != "new-rotating-rt" || r.Form.Get("grant_type") != "refresh_token" {
							t.Error("refresh changed credential route")
						}
						sendJSON(w, 200, map[string]any{"access_token": "refreshed-at", "refresh_token": "rotated-again-rt"})
					case "/oauth/token", "/api/accounts/oauth/token":
						if r.URL.Path != tokenPath {
							t.Error("wrong route token endpoint")
						}
						var fields map[string]string
						if route == "web" {
							if r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Origin") != "https://platform.openai.com" || r.Header.Get("Referer") != "https://platform.openai.com/" || r.Header.Get("Auth0-Client") != accountOAuthWebAuth0Client {
								t.Error("Web token headers mismatch")
							}
							if err := json.NewDecoder(r.Body).Decode(&fields); err != nil {
								t.Error(err)
							}
						} else {
							if r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
								t.Error("Codex token encoding mismatch")
							}
							if err := r.ParseForm(); err != nil {
								t.Error(err)
							}
							fields = map[string]string{}
							for key := range r.Form {
								fields[key] = r.Form.Get(key)
							}
						}
						if fields["code_verifier"] != session.Verifier || fields["client_id"] != provider.ClientID || fields["grant_type"] != "authorization_code" || fields["code"] != "login-code" || fields["redirect_uri"] != provider.RedirectURI {
							t.Error("incomplete PKCE token exchange")
						}
						rt := "new-rotating-rt"
						if mode == "missing-rt" {
							rt = ""
						}
						email, clientID := in.Email, provider.ClientID
						if mode == "email-mismatch" {
							email = "other@example.invalid"
						}
						if mode == "client-mismatch" {
							clientID = "different-oauth-client"
						}
						at := oauthIdentityToken(map[string]any{"sub": "login-user", "email": email, "azp": clientID, "https://api.openai.com/auth": map[string]any{"chatgpt_plan_type": "plus"}})
						if mode == "missing-at" {
							at = ""
						}
						sendJSON(w, 200, map[string]any{"access_token": at, "refresh_token": rt, "id_token": oauthIdentityToken(map[string]any{"email": email})})
					default:
						t.Error("unexpected HTTP request", r.URL.Path)
						http.NotFound(w, r)
					}
				}))
				defer server.Close()
				provider.AuthorizeURL = server.URL + authorizePath
				provider.TokenURL = server.URL + tokenPath
				manager.providers[route] = provider
				start, err := manager.start(in.Email, route, in.GroupID)
				if err != nil {
					t.Fatal(err)
				}
				session = manager.sessions[start.SessionID]
				c := testConfig(t)
				c.OAuthURL = server.URL + "/refresh"
				native, err := NewNative(c, NewPool(nil, 1), newMemoryStore())
				if err != nil {
					t.Fatal(err)
				}
				defer native.Close()
				s := native.session(Account{ID: uuid.NewString()})
				sessionDeviceID = s.a.DeviceID
				defer s.close()
				client := passwordLoginClient{s: s, oauth: session, origin: server.URL, sentinelToken: func(context.Context, string) (string, string, error) { return "sentinel-fixture", "so-fixture", nil }}
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				tokens, err := client.run(ctx, in, start.AuthorizeURL, func(string) {})
				if mode == "success" || mode == "no-mfa" || mode == "consent" {
					if err != nil {
						t.Fatal(err)
					}
					var fields map[string]any
					json.Unmarshal(tokens, &fields)
					if str(obj(fields["source_record"])["raw_line"]) != "fixture-row" {
						t.Fatal("login token record lost TXT source")
					}
					if fields["refresh_token"] != "new-rotating-rt" || fields["password"] != in.Password || fields["route"] != route || fields["client_id"] != provider.ClientID || fields["group_id"] != in.GroupID || fields["last_token_refresh_at"] == nil || fields["device_id"] != s.a.DeviceID {
						t.Fatal("incomplete stored credentials")
					}
					account, err := parseAccountRow(tokens, nil)
					if err != nil {
						t.Fatal(err)
					}
					refreshed, err := native.refreshToken(ctx, account)
					if err != nil || refreshed.AccessToken != "refreshed-at" || refreshed.RefreshToken != "rotated-again-rt" || refreshed.ClientID != provider.ClientID || refreshed.Route != route {
						t.Fatal("new login credentials failed same-client refresh", err)
					}
				} else {
					expected := map[string]string{"email-otp": "login_email_verification_required", "phone": "login_phone_verification_required", "wrong-password": "login_password_invalid", "bad-state": "oauth_state_mismatch", "off-origin": "login_redirect_blocked", "missing-rt": "login_tokens_missing", "missing-totp": "login_totp_required", "missing-at": "login_tokens_missing", "email-mismatch": "login_identity_mismatch", "client-mismatch": "login_client_mismatch"}[mode]
					if err == nil || AsError(err).Code != expected {
						t.Fatalf("expected %s, got %v", expected, err)
					}
					if strings.Contains(err.Error(), in.Password) || strings.Contains(err.Error(), "secret-raw-error") {
						t.Fatal("login error leaked secret/raw response")
					}
					if (mode == "email-otp" || mode == "phone") && len(calls) != 3 {
						t.Fatal("continued login after interactive validation", calls)
					}
					if mode != "missing-rt" && mode != "missing-at" && mode != "email-mismatch" && mode != "client-mismatch" {
						for _, path := range calls {
							if path == tokenPath {
								t.Fatal("exchanged token despite invalid flow")
							}
						}
					}
				}
			})
		}
	}
}
func TestLoginCredentialReplacementDoesNotRestoreOldTokens(t *testing.T) {
	a := testAccounts(1)[0]
	a.Route = "codex"
	a.AccessToken = "old-at"
	a.RefreshToken = "old-rt"
	a.Enabled = false
	a.GroupID = "keep-group"
	a.Quota = new(float64)
	*a.Quota = 3
	a.LastTokenRefreshAt = time.Now().Add(-time.Hour)
	pool := NewPool([]Account{a}, 1)
	fresh := a
	fresh.AccessToken = "new-at"
	fresh.RefreshToken = "new-rt"
	fresh.IDToken = "new-id"
	fresh.ClientID = "new-client"
	fresh.LastTokenRefreshAt = time.Now()
	fresh.Extra = map[string]json.RawMessage{"password": compactJSON("new-password"), "totp_secret": compactJSON("new-totp"), "source_record": compactJSON(map[string]any{"raw_line": "fresh-source"})}
	pool.replaceLoginCredentials(fresh)
	a.LastRefreshAt = time.Now()
	a.VerifiedAt = time.Now()
	a.Extra = map[string]json.RawMessage{"password": compactJSON("old-password")}
	got := pool.UpdateCredentials(a)
	if got.AccessToken != "new-at" || got.RefreshToken != "new-rt" || got.IDToken != "new-id" || got.ClientID != "new-client" || got.Enabled || got.GroupID != "keep-group" || got.Quota == nil || *got.Quota != 3 || string(got.Extra["password"]) != `"new-password"` || string(got.Extra["source_record"]) != `{"raw_line":"fresh-source"}` {
		t.Fatal("stale metadata replaced credentials or manual account state")
	}
}
func TestAccountCredentialGateCancellationAndCleanup(t *testing.T) {
	n := &Native{}
	release, err := n.lockAccountCredentials(context.Background(), "account")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if _, err = n.lockAccountCredentials(ctx, "account"); err == nil {
		t.Fatal("duplicate account lock ignored cancellation")
	}
	// Another identity is not blocked by this account's in-flight RT rotation.
	other, err := n.lockAccountCredentials(context.Background(), "other")
	if err != nil {
		t.Fatal(err)
	}
	other()
	release()
	if len(n.credentialLocks) != 0 {
		t.Fatal("idle account locks leaked")
	}
}

func TestPasswordLoginRejectsMismatchedSessionRoute(t *testing.T) {
	client := passwordLoginClient{oauth: &accountOAuthSession{Route: "web"}}
	_, err := client.run(context.Background(), passwordLoginInput{Route: "codex"}, "https://auth.openai.com/oauth/authorize", func(string) { t.Fatal("mismatched route started login") })
	if err == nil || AsError(err).Code != "login_route_mismatch" {
		t.Fatal("mismatched route accepted", err)
	}
}
