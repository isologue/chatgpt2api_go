package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	httpx "github.com/bogdanfinn/fhttp"
	tlsclient "github.com/bogdanfinn/tls-client"
	"github.com/google/uuid"
)

type blockedLoginNetwork struct {
	tlsclient.HttpClient
	calls atomic.Int32
}

func (c *blockedLoginNetwork) Do(*httpx.Request) (*httpx.Response, error) {
	c.calls.Add(1)
	return nil, fmt.Errorf("network disabled by login recovery test")
}

func TestPostgresPasswordLoginPersistenceAndRecovery(t *testing.T) {
	for _, route := range []string{"codex", "web"} {
		t.Run(route, func(t *testing.T) { testPostgresPasswordLoginPersistenceAndRecovery(t, route) })
	}
}

func testPostgresPasswordLoginPersistenceAndRecovery(t *testing.T, route string) {
	database := os.Getenv("CORE_TEST_DATABASE_URL")
	if database == "" {
		t.Skip("requires dedicated CORE_TEST_DATABASE_URL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pg, err := OpenPostgres(ctx, database, 8)
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Close()
	if err = pg.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	group := "password_login_" + uuid.NewString()
	if _, err = pg.db.Exec(ctx, "INSERT INTO core_account_groups(id,name)VALUES($1,$1)", group); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = pg.db.Exec(context.Background(), "DELETE FROM core_account_logins WHERE group_id=$1", group)
		_, _ = pg.db.Exec(context.Background(), "DELETE FROM core_accounts WHERE group_id=$1", group)
		_, _ = pg.db.Exec(context.Background(), "DELETE FROM core_account_groups WHERE id=$1", group)
	}()
	c := testConfig(t)
	pool := NewPool(nil, 1)
	native, err := NewNative(c, pool, pg)
	if err != nil {
		t.Fatal(err)
	}
	defer native.Close()
	blocked := &blockedLoginNetwork{HttpClient: native.http}
	native.http = blocked
	engine := NewEngine(c, pool, pg, native)
	defer engine.Close()
	api := &API{Engine: engine}
	mux := http.NewServeMux()
	api.registerPasswordLogin(mux)
	parsed, err := parsePasswordLoginText("卡密导出\n账号----密码----AT\nlogin-"+group+"@example.invalid----private-password----GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ----private-extra", "fixture.txt")
	if err != nil {
		t.Fatal(err)
	}
	in := parsed[0]
	in.GroupID, in.Route = group, route
	provider := newAccountOAuthManager().providers[route]
	id, err := pg.saveLoginInput(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	tokens := func(at, rt string, when time.Time) json.RawMessage {
		return compactJSON(map[string]any{
			"email": in.Email, "access_token": oauthIdentityToken(map[string]any{"sub": group, "email": in.Email, "jti": at, "https://api.openai.com/auth": map[string]any{"chatgpt_account_id": group}}), "refresh_token": rt, "id_token": "private-id-token", "client_id": provider.ClientID, "route": route, "group_id": group, "password": in.Password, "totp_secret": in.TOTPSecret, "last_token_refresh_at": when, "device_id": "login-device", "user_agent": defaultUA})
	}
	raw := tokens("at-one", "private-rt-one", time.Now())
	if err = api.keepLoginTokens(pg, id, raw); err != nil {
		t.Fatal(err)
	}
	if _, err = api.runPasswordLogin(pg, id, time.Second); err != nil {
		t.Fatal(err)
	}
	var accountID string
	var status string
	if err = pg.db.QueryRow(ctx, "SELECT status,account_id FROM core_account_logins WHERE id=$1", id).Scan(&status, &accountID); err != nil || status != "succeeded" {
		t.Fatal("successful login not recorded", status, err)
	}
	account, ok := pool.Get(accountID)
	if !ok || account.GroupID != group || account.RefreshToken != "private-rt-one" || account.Route != route || account.ClientID != provider.ClientID {
		t.Fatal("login did not install correct account")
	}
	t.Run("different-route-never-overwrites-credentials", func(t *testing.T) {
		otherRoute := "web"
		if route == "web" {
			otherRoute = "codex"
		}
		otherProvider := newAccountOAuthManager().providers[otherRoute]
		var conflicting map[string]any
		json.Unmarshal(raw, &conflicting)
		conflicting["route"], conflicting["client_id"] = otherRoute, otherProvider.ClientID
		if _, err := api.installLoginAccount(ctx, pg, compactJSON(conflicting)); err == nil || AsError(err).Code != "login_route_conflict" {
			t.Fatal("different-route authorization overwrote existing identity", err)
		}
		current, _ := pool.Get(accountID)
		if current.Route != route || current.ClientID != provider.ClientID || current.RefreshToken != account.RefreshToken {
			t.Fatal("conflicting route changed existing account")
		}
	})
	t.Run("cached-credentials-must-match-route", func(t *testing.T) {
		for _, field := range []string{"route", "client_id"} {
			var wrong map[string]any
			json.Unmarshal(raw, &wrong)
			wrong[field] = "mismatched-value"
			if err := api.keepLoginTokens(pg, id, compactJSON(wrong)); err != nil {
				t.Fatal(err)
			}
			if _, err := api.runPasswordLogin(pg, id, time.Second); err == nil || AsError(err).Code != "login_route_mismatch" {
				t.Fatal("cached credentials of wrong route/client accepted", field, err)
			}
			current, _ := pool.Get(accountID)
			if current.Route != route || current.ClientID != provider.ClientID || current.RefreshToken != account.RefreshToken {
				t.Fatal("mismatched cache changed account")
			}
		}
		if err := api.keepLoginTokens(pg, id, raw); err != nil {
			t.Fatal(err)
		}
	})
	// Explicitly reauthenticate an existing identity, without duplicating it or
	// undoing an operator's manual disable/group choices.
	if err = pg.SetAccountEnabled(ctx, accountID, false); err != nil {
		t.Fatal(err)
	}
	pool.SetEnabled(accountID, false)
	raw = tokens("at-two", "private-rt-two", time.Now().Add(time.Second))
	if err = api.keepLoginTokens(pg, id, raw); err != nil {
		t.Fatal(err)
	}
	if _, err = api.runPasswordLogin(pg, id, time.Second); err != nil {
		t.Fatal(err)
	}
	updated, _ := pool.Get(accountID)
	if updated.Enabled || updated.RefreshToken != "private-rt-two" || updated.GroupID != group || pool.Snapshot()["total_accounts"] != 1 {
		t.Fatal("reauthentication duplicated or re-enabled an account")
	}
	// A retained login result may be older than a later RT rotation. Retrying
	// the save must not overwrite that newer RT, even after a DB write failure.
	newer := updated
	newer.AccessToken = "rotated-again-at"
	newer.RefreshToken = "rotated-again-rt"
	newer.LastTokenRefreshAt = time.Now().Add(2 * time.Second)
	pool.UpdateCredentials(newer)
	if _, err = api.runPasswordLogin(pg, id, time.Second); err != nil {
		t.Fatal(err)
	}
	var stored []byte
	if err = pg.db.QueryRow(ctx, "SELECT data FROM core_accounts WHERE id=$1", accountID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	var persisted Account
	json.Unmarshal(stored, &persisted)
	if persisted.RefreshToken != "rotated-again-rt" || persisted.Enabled {
		t.Fatal("old saved login result restored a superseded RT")
	}
	loadedInput, _, err := pg.loadLoginInput(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var stagedSource, storedSource, expectedSource any
	json.Unmarshal(loadedInput.SourceRecord, &stagedSource)
	json.Unmarshal(in.SourceRecord, &expectedSource)
	if string(compactJSON(stagedSource)) != string(compactJSON(expectedSource)) {
		t.Fatal("TXT metadata lost from login staging")
	}
	storedAccount, ok := pool.Get(accountID)
	json.Unmarshal(storedAccount.Extra["source_record"], &storedSource)
	if !ok || string(compactJSON(storedSource)) != string(compactJSON(expectedSource)) {
		t.Fatal("TXT metadata lost from installed account")
	}
	for _, method := range []string{"GET", "POST", "DELETE"} {
		path := "/admin/accounts/password-login"
		if method == "DELETE" {
			path += "/" + id
		}
		if w := requestJSON(t, mux, method, path, "{}", c.APIKey); w.Code != 401 {
			t.Fatal("caller key accessed account credentials", method, w.Code)
		}
	}
	w := requestJSON(t, mux, "GET", "/admin/accounts/password-login", "", c.AdminKey)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, secret := range []string{in.Password, in.TOTPSecret, "private-rt", "private-id-token", "access_token", "refresh_token", "private-extra", "raw_line", "source_record"} {
		if strings.Contains(w.Body.String(), secret) {
			t.Fatal("login record list leaked secret", secret)
		}
	}
	for _, payload := range []map[string]any{
		{"accounts_text": "user@example.invalid----password----invalid-2fa"},
		{"accounts_text": "user@example.invalid----password", "ids": []string{id}},
	} {
		if bad := requestJSON(t, mux, "POST", "/admin/accounts/password-login", string(compactJSON(payload)), c.AdminKey); bad.Code != 400 {
			t.Fatal("invalid TXT request was accepted", bad.Code)
		}
	}
	if w = requestJSON(t, mux, "POST", "/admin/accounts/password-login", string(compactJSON(map[string]any{"ids": []string{id}})), c.AdminKey); w.Code != 409 {
		t.Fatal("successful login allowed reinstallation of old credentials", w.Code, w.Body.String())
	}
	// Reboot recovery separates a never-authorized record from an already
	// authorized one; both are safely retryable and no network request is made.
	if err = pg.setLoginState(ctx, id, "running", "", "", "", ""); err != nil {
		t.Fatal(err)
	}
	pending := in
	pending.Email = "pending-" + in.Email
	pendingID, err := pg.saveLoginInput(ctx, pending)
	if err != nil {
		t.Fatal(err)
	}
	if err = pg.RecoverAdminJobs(ctx); err != nil {
		t.Fatal(err)
	}
	if err = pg.db.QueryRow(ctx, "SELECT status FROM core_account_logins WHERE id=$1", id).Scan(&status); err != nil || status != "credentials_ready" {
		t.Fatal("restart discarded cached login result", status, err)
	}
	var pendingStatus string
	if err = pg.db.QueryRow(ctx, "SELECT status FROM core_account_logins WHERE id=$1", pendingID).Scan(&pendingStatus); err != nil || pendingStatus != "interrupted" {
		t.Fatal("restart left pending record running", pendingStatus, err)
	}
	// Asynchronous API retries reuse cached credentials and produce persisted
	// progress/results in the existing admin-job/notification API.
	w = requestJSON(t, mux, "POST", "/admin/accounts/password-login", string(compactJSON(map[string]any{"ids": []string{id}, "concurrency": 1000, "timeout_seconds": 10})), c.AdminKey)
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	var job adminJob
	json.Unmarshal(w.Body.Bytes(), &job)
	defer pg.db.Exec(context.Background(), "DELETE FROM core_admin_jobs WHERE id=$1", job.ID)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		job, err = pg.GetAdminJob(ctx, job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if job.Status != "running" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if job.Status != "completed" || job.Succeeded != 1 || job.Failed != 0 || job.Processed != 1 {
		t.Fatal("background login save failed", job)
	}
	jobs, err := pg.ListAccountJobs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, j := range jobs {
		if j.ID == job.ID {
			found = true
		}
	}
	if !found {
		t.Fatal("login job missing from notification list")
	}
	t.Run("txt-api-save-with-cached-tokens", func(t *testing.T) {
		// A complete text request must pass parsing, staging and installation.
		// Cached fixture tokens keep this integration check entirely offline.
		if err := pg.setLoginState(ctx, id, "credentials_ready", "", "", "", ""); err != nil {
			t.Fatal(err)
		}
		payload := map[string]any{
			"accounts_text":   "卡密导出\n账号----密码----AT\n" + in.Email + "----private-password----" + in.TOTPSecret + "----api-import-extra",
			"source_filename": "api-fixture.txt", "group_id": group, "route": route, "concurrency": 5, "timeout_seconds": 10,
		}
		response := requestJSON(t, mux, "POST", "/admin/accounts/password-login", string(compactJSON(payload)), c.AdminKey)
		if response.Code != 202 {
			t.Fatal("valid TXT request rejected", response.Code, response.Body.String())
		}
		var textJob adminJob
		json.Unmarshal(response.Body.Bytes(), &textJob)
		defer pg.db.Exec(context.Background(), "DELETE FROM core_admin_jobs WHERE id=$1", textJob.ID)
		until := time.Now().Add(5 * time.Second)
		for time.Now().Before(until) {
			var err error
			textJob, err = pg.GetAdminJob(ctx, textJob.ID)
			if err != nil {
				t.Fatal(err)
			}
			if textJob.Status != "running" {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if textJob.Status != "completed" || textJob.Succeeded != 1 || textJob.Failed != 0 {
			t.Fatal("TXT task did not complete", textJob)
		}
		account, ok := pool.Get(accountID)
		var source struct {
			Filename     string   `json:"filename"`
			ExtraColumns []string `json:"extra_columns"`
		}
		if err := json.Unmarshal(account.Extra["source_record"], &source); err != nil {
			t.Fatal(err)
		}
		if !ok || source.Filename != "api-fixture.txt" || len(source.ExtraColumns) != 1 || source.ExtraColumns[0] != "api-import-extra" {
			t.Fatal("TXT HTTP request lost metadata during credential replacement")
		}
	})
	// Simulate PostgreSQL rejecting just the token write. A synced private
	// recovery file retains the RT, and the next retry saves it without login.
	constraint := "login_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err = pg.db.Exec(ctx, "ALTER TABLE core_account_logins ADD CONSTRAINT "+constraint+" CHECK (id<>'"+pendingID+"' OR tokens IS NULL)"); err != nil {
		t.Fatal(err)
	}
	defer pg.db.Exec(context.Background(), "ALTER TABLE core_account_logins DROP CONSTRAINT IF EXISTS "+constraint)
	if err = api.keepLoginTokens(pg, pendingID, raw); err == nil || AsError(err).Code != "login_tokens_recovery_saved" {
		t.Fatal("failed DB token save did not retain recovery file", err)
	}
	recovered, err := api.recoverLoginTokens(pendingID)
	if err != nil || string(recovered) != string(raw) {
		t.Fatal("recovery data missing", err)
	}
	info, err := os.Stat(api.loginRecoveryPath(pendingID))
	if err != nil || info.Size() == 0 {
		t.Fatal("no persisted recovery copy", err)
	}
	// The recovery copy exists, but neither encoded separators nor dot-path
	// requests may expose it through the public image endpoint.
	handler := NewHandler(engine)
	for _, path := range []string{"/images/.login-recovery/" + pendingID + ".json", "/images/.login-recovery%2F" + pendingID + ".json"} {
		response := requestJSON(t, handler, "GET", path, "", "")
		if response.Code == 200 || strings.Contains(response.Body.String(), "private-rt") {
			t.Fatal("public image route exposed recovery tokens")
		}
	}
	if _, err = pg.db.Exec(ctx, "ALTER TABLE core_account_logins DROP CONSTRAINT "+constraint); err != nil {
		t.Fatal(err)
	}
	// Set the matching email: this test exercises the save-only recovery path.
	pending.Email = in.Email
	if _, err = pg.db.Exec(ctx, "UPDATE core_account_logins SET credentials=$2 WHERE id=$1", pendingID, compactJSON(pending)); err != nil {
		t.Fatal(err)
	}
	if _, err = api.runPasswordLogin(pg, pendingID, time.Second); err != nil {
		t.Fatal("recovery retry failed", err)
	}
	if _, err = os.Stat(api.loginRecoveryPath(pendingID)); !os.IsNotExist(err) {
		t.Fatal("successful recovery left a redundant token file")
	}
	if blocked.calls.Load() != 0 {
		t.Fatal("cached credentials unexpectedly triggered new login", blocked.calls.Load())
	}
	if w = requestJSON(t, mux, "DELETE", "/admin/accounts/password-login/"+id, "", c.AdminKey); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if _, ok = pool.Get(accountID); !ok {
		t.Fatal("deleting login record removed the account")
	}

}
