package core

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAccountImportPreviewFormatsAndRoutes(t *testing.T) {
	for _, tc := range []struct {
		name, body, route, format string
		total, valid, web, codex  int
	}{
		{"cpa", `{"type":"codex","access_token":"private-at","refresh_token":"private-rt","password":"private-password","totp_secret":"private-totp"}`, "codex", "CPA / Codex JSON", 1, 1, 0, 1},
		{"nested-sub", `{"data":{"type":"sub2api-data","version":1,"accounts":[{"type":"oauth","credentials":{"access_token":"private-at","client_id":"app_EMoamEEZ73f0CkXaXp7hrann"}}]}}`, "codex", "Sub2API", 1, 1, 0, 1},
		{"bare-at", `{"access_token":"private-at"}`, "web", "账号 JSON", 1, 1, 1, 0},
		{"mixed", `[{"route":"web","access_token":"private-at"},{"type":"codex","access_token":"second-private-at"}]`, "auto", "账号 JSON", 2, 2, 1, 1},
		{"explicit-route-wins", `{"route":"web","client_id":"app_EMoamEEZ73f0CkXaXp7hrann","access_token":"private-at"}`, "web", "账号 JSON", 1, 1, 1, 0},
		{"partial", `[{"access_token":"private-at"},{"refresh_token":"private-rt"}]`, "web", "账号 JSON", 2, 1, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/", strings.NewReader(tc.body))
			p, err := inspectAccountImport(r, 1<<20)
			if err != nil {
				t.Fatal(err)
			}
			if p.Total != tc.total || p.Valid != tc.valid || p.Invalid != tc.total-tc.valid || p.Routes["web"] != tc.web || p.Routes["codex"] != tc.codex || p.SuggestedRoute != tc.route || p.Formats[tc.format] == 0 {
				t.Fatalf("unexpected summary: %+v", p)
			}
			text := string(compactJSON(p))
			for _, secret := range []string{"private-at", "private-rt", "private-password", "private-totp"} {
				if strings.Contains(text, secret) {
					t.Fatal("preview leaked credential")
				}
			}
		})
	}
	rows := make([]string, 60)
	for i := range rows {
		rows[i] = `{"refresh_token":"private-rt"}`
	}
	p, err := inspectAccountImport(httptest.NewRequest("POST", "/", strings.NewReader("["+strings.Join(rows, ",")+"]")), 1<<20)
	if err != nil || p.Total != 60 || p.Invalid != 60 || len(p.Errors) != 20 {
		t.Fatal("preview error list not bounded", err)
	}
	for _, body := range []string{"[]", `{"accounts":[`, `{"accounts":[],"accounts":[]}`} {
		if _, err := inspectAccountImport(httptest.NewRequest("POST", "/", strings.NewReader(body)), 1<<20); err == nil {
			t.Fatal("invalid import accepted")
		}
	}
	if _, err := inspectAccountImport(httptest.NewRequest("POST", "/", strings.NewReader(`{"access_token":"large"}`)), 4); err == nil || AsError(err).Status != 413 {
		t.Fatal("preview size limit ignored", err)
	}
}

func TestImportPreviewEndpointsAreReadOnly(t *testing.T) {
	c := testConfig(t)
	c.ImportMaxMiB = 1
	// No usable generator or database: previews must not need either.
	e := NewEngine(c, NewPool(nil, 1), newMemoryStore(), nil)
	defer e.Close()
	mux := NewHandler(e)
	text := "卡密导出\n账号----密码----AT\nuser@example.invalid----private-password----JBSWY3DPEHPK3PXP----private-extra"
	login := string(compactJSON(map[string]any{"accounts_text": text, "route": "web"}))
	for _, tc := range []struct{ path, body string }{
		{"/admin/accounts/import/preview", `{"type":"codex","access_token":"private-at"}`},
		{"/admin/accounts/password-login/preview", login},
	} {
		for _, key := range []string{"", c.APIKey} {
			if w := requestJSON(t, mux, "POST", tc.path, tc.body, key); w.Code != 401 {
				t.Fatal("non-admin preview accepted", w.Code)
			}
		}
		e.importBusy.Store(true)
		e.loginBusy.Store(true)
		w := requestJSON(t, mux, "POST", tc.path, tc.body, c.AdminKey)
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		var p accountImportPreview
		json.Unmarshal(w.Body.Bytes(), &p)
		if p.Total != 1 || p.Valid != 1 {
			t.Fatal("preview count wrong")
		}
		if strings.Contains(tc.path, "password-login") && p.Routes["web"] != 1 {
			t.Fatal("password route override missing")
		}
		if !e.importBusy.Load() || !e.loginBusy.Load() {
			t.Fatal("preview changed job busy state")
		}
		for _, secret := range []string{"private-at", "private-password", "private-extra", "JBSWY3DPEHPK3PXP"} {
			if strings.Contains(w.Body.String(), secret) {
				t.Fatal("preview leaked secret")
			}
		}
	}
	w := requestJSON(t, mux, "POST", "/admin/accounts/password-login/preview", `{"accounts":[{"email":"one@example.invalid","password":"private-password"},{"email":"bad","password":"private-password"}]}`, c.AdminKey)
	var partial accountImportPreview
	json.Unmarshal(w.Body.Bytes(), &partial)
	if w.Code != 200 || partial.Total != 2 || partial.Valid != 1 || partial.Invalid != 1 {
		t.Fatal("invalid password entry not shown")
	}
	w = requestJSON(t, mux, "POST", "/admin/accounts/password-login/preview", `{"accounts_text":"user@example.invalid----private-password----invalid-2fa"}`, c.AdminKey)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "第 1 行") || strings.Contains(w.Body.String(), "private-password") {
		t.Fatal("bad TXT diagnostics unsafe", w.Code)
	}
	w = requestJSON(t, mux, "POST", "/admin/accounts/password-login/preview", `{"ids":["login_fixture"]}`, c.AdminKey)
	if w.Code != 400 {
		t.Fatal("ID retry accepted for preview")
	}
	body := string(compactJSON(map[string]any{"accounts_text": strings.Repeat("x", 2<<20)}))
	if w = requestJSON(t, mux, "POST", "/admin/accounts/password-login/preview", body, c.AdminKey); w.Code != 413 {
		t.Fatal("password preview size limit ignored", w.Code)
	}
}

func TestPostgresImportRouteOverride(t *testing.T) {
	pg, ctx := accountTestDB(t)
	c := testConfig(t)
	e := NewEngine(c, NewPool(nil, 1), pg, nil)
	defer e.Close()
	h := NewHandler(e)
	for _, route := range []string{"auto", "web", "codex"} {
		body := string(compactJSON([]map[string]any{
			{"access_token": "preview-" + route + "-one", "refresh_token": "private-rt", "type": "codex", "custom": "keep-original"},
			{"access_token": "preview-" + route + "-two", "route": "web"},
		}))
		// Preview causes no account, staging or job writes.
		var before, after int
		query := "SELECT (SELECT count(*) FROM core_accounts)+(SELECT count(*) FROM core_admin_jobs)+(SELECT count(*) FROM core_account_logins)"
		if err := pg.db.QueryRow(ctx, query).Scan(&before); err != nil {
			t.Fatal(err)
		}
		w := requestJSON(t, h, "POST", "/admin/accounts/import/preview", body, c.AdminKey)
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		w = requestJSON(t, h, "POST", "/admin/accounts/password-login/preview", `{"accounts_text":"user@example.invalid----private-password"}`, c.AdminKey)
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
		if err := pg.db.QueryRow(ctx, query).Scan(&after); err != nil || before != after {
			t.Fatal("preview wrote business state", err)
		}
		w = requestJSON(t, h, "POST", "/admin/accounts/import?route="+route, body, c.AdminKey)
		if w.Code != 202 {
			t.Fatal(w.Code, w.Body.String())
		}
		var job adminJob
		json.Unmarshal(w.Body.Bytes(), &job)
		job = waitImportJob(t, pg, job.ID, 5*time.Second)
		if job.Imported != 2 || job.Failed != 0 {
			t.Fatal("override import failed", job)
		}
		for i, suffix := range []string{"one", "two"} {
			var raw []byte
			if err := pg.db.QueryRow(ctx, "SELECT data FROM core_accounts WHERE access_fingerprint=$1", Fingerprint("preview-"+route+"-"+suffix)).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var a Account
			json.Unmarshal(raw, &a)
			expected := route
			if route == "auto" {
				expected = []string{"codex", "web"}[i]
			}
			if a.Route != expected {
				t.Fatal("wrong persisted route", a.Route, expected)
			}
			if i == 0 && (a.RefreshToken != "private-rt" || !strings.Contains(string(a.Extra["source_record"]), "keep-original")) {
				t.Fatal("route override changed credentials or lost original JSON")
			}
			if inPool, ok := e.Pool.Get(a.ID); !ok || inPool.Route != expected {
				t.Fatal("in-memory route differs")
			}
		}
	}
	if w := requestJSON(t, h, "POST", "/admin/accounts/import?route=wrong", `{"access_token":"private-at"}`, c.AdminKey); w.Code != 400 {
		t.Fatal("invalid override accepted")
	}
	// Duplicate imports must not silently change existing credentials or route.
	w := requestJSON(t, h, "POST", "/admin/accounts/import?route=web", `{"type":"codex","access_token":"preview-codex-one","refresh_token":"other-rt"}`, c.AdminKey)
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	var job adminJob
	json.Unmarshal(w.Body.Bytes(), &job)
	job = waitImportJob(t, pg, job.ID, 5*time.Second)
	var raw []byte
	if err := pg.db.QueryRow(ctx, "SELECT data FROM core_accounts WHERE access_fingerprint=$1", Fingerprint("preview-codex-one")).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var kept Account
	json.Unmarshal(raw, &kept)
	if job.Duplicates != 1 || kept.Route != "codex" || kept.RefreshToken != "private-rt" {
		t.Fatal("duplicate override changed primary credentials/route")
	}
}
