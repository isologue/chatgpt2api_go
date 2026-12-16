package core

import (
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"testing"
	"time"
)

func TestReadConsoleQueryAccountCredentials(t *testing.T) {
	for _, value := range []string{"", "true", "false"} {
		q, err := readConsoleQuery(httptest.NewRequest("GET", "/admin/accounts?credentials_complete="+value, nil))
		if err != nil || q.CredentialsComplete != value {
			t.Fatalf("filter %q not preserved: %+v %v", value, q, err)
		}
	}
	for _, value := range []string{"all", "1", "TRUE", "null", "true OR 1=1"} {
		_, err := readConsoleQuery(httptest.NewRequest("GET", "/admin/accounts?credentials_complete="+url.QueryEscape(value), nil))
		if err == nil || AsError(err).Code != "invalid_credentials_filter" {
			t.Fatalf("invalid credentials filter accepted: %q", value)
		}
		if accountCredentialsSQL(value) != " AND false" {
			t.Fatal("invalid internal filter could broaden selection")
		}
	}
}

func TestPostgresAccountCredentialsFilter(t *testing.T) {
	pg, ctx := accountTestDB(t)
	accounts := testAccounts(6)
	for i := range accounts {
		accounts[i].Route, accounts[i].Plan = "web", "free"
	}
	accounts[0].Extra = map[string]json.RawMessage{"password": compactJSON("fixture-password"), "totp_secret": compactJSON("fixture-totp")}
	accounts[1].Extra = map[string]json.RawMessage{"password_enc": compactJSON("fixture-encrypted-password"), "totp_secret_enc": compactJSON("fixture-encrypted-totp")}
	accounts[2].Extra = map[string]json.RawMessage{"password": compactJSON("fixture-password")}
	accounts[3].Extra = map[string]json.RawMessage{"totp_secret": compactJSON("fixture-totp")}
	accounts[4].Extra = accounts[0].Extra
	accounts[4].Email = " \t\r\n"
	accounts[5].Extra = map[string]json.RawMessage{"password": compactJSON(" "), "totp_secret": compactJSON(""), "mfa_enabled": compactJSON(true)}
	added, err := pg.InsertManagedAccounts(ctx, accounts)
	if err != nil {
		t.Fatal(err)
	}
	c := testConfig(t)
	m := newMockUpstream(t)
	c.UpstreamURL = m.server.URL
	c.Proxy = proxyConfig{Mode: "direct"}
	pool := NewPool(added, 1)
	native, err := NewNative(c, pool, pg)
	if err != nil {
		t.Fatal(err)
	}
	defer native.Close()
	e := NewEngine(c, pool, pg, native)
	defer e.Close()
	h := NewHandler(e)

	for _, tc := range []struct {
		filter string
		ids    []string
	}{
		{"", []string{"a-0", "a-1", "a-2", "a-3", "a-4", "a-5"}},
		{"true", []string{"a-0", "a-1"}},
		{"false", []string{"a-2", "a-3", "a-4", "a-5"}},
	} {
		t.Run("filter="+tc.filter, func(t *testing.T) {
			q := consoleQuery{Limit: 1, CredentialsComplete: tc.filter, Route: "web", Plan: "free", GroupID: "ungrouped"}
			var ids []string
			for pages := 0; pages < 10; pages++ {
				page, err := pg.ConsoleAccounts(ctx, q)
				if err != nil {
					t.Fatal(err)
				}
				for _, item := range page["items"].([]map[string]any) {
					ids = append(ids, item["id"].(string))
				}
				q.Cursor = page["next_cursor"].(string)
				if q.Cursor == "" {
					break
				}
			}
			if !reflect.DeepEqual(ids, tc.ids) {
				t.Fatalf("list: got %v want %v", ids, tc.ids)
			}
			selection := withAccountQuery(ctx, q)
			if count, err := pg.AccountCountMatching(selection, "", ""); err != nil || count != len(tc.ids) {
				t.Fatalf("count: %d %v", count, err)
			}
			matches, err := pg.AccountIDsMatching(selection, "", 100, "", "")
			if err != nil || !reflect.DeepEqual(matches, tc.ids) {
				t.Fatalf("all-matching: %v %v", matches, err)
			}
			file, total, err := pg.snapshotAccountSelection(ctx, q)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { file.Close(); os.Remove(file.Name()) }()
			var snapshot []string
			decoder := json.NewDecoder(file)
			for {
				var id string
				err := decoder.Decode(&id)
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				snapshot = append(snapshot, id)
			}
			if total != len(tc.ids) || !reflect.DeepEqual(snapshot, tc.ids) {
				t.Fatalf("snapshot: %v", snapshot)
			}
			for _, endpoint := range []string{"/admin/accounts", "/admin/accounts/count", "/admin/accounts/export"} {
				w := requestJSON(t, h, "GET", endpoint+"?credentials_complete="+tc.filter, "", c.AdminKey)
				if w.Code != 200 {
					t.Fatalf("%s: %d %s", endpoint, w.Code, w.Body.String())
				}
				switch endpoint {
				case "/admin/accounts/count":
					var data struct {
						Total int `json:"total"`
					}
					json.Unmarshal(w.Body.Bytes(), &data)
					if data.Total != len(tc.ids) {
						t.Fatal("HTTP count ignored filter")
					}
				case "/admin/accounts/export":
					var rows []Account
					if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil || len(rows) != len(tc.ids) {
						t.Fatal("export ignored filter", err)
					}
					for i, row := range rows {
						if row.ID != tc.ids[i] {
							t.Fatal("export escaped filter")
						}
					}
				}
			}
		})
	}
	// Combine credentials with existing status, search, group, route, plan and date filters.
	combined := consoleQuery{Limit: 20, CredentialsComplete: "true", Route: "codex"}
	if data, err := pg.ConsoleAccounts(ctx, combined); err != nil || len(data["items"].([]map[string]any)) != 0 {
		t.Fatal("route intersection failed", err)
	}
	from, to := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	combined = consoleQuery{Limit: 20, CredentialsComplete: "true", Search: accounts[0].Email, Status: "enabled", GroupID: "ungrouped", Route: "web", Plan: "free", ImportedFrom: &from, ImportedTo: &to}
	if count, err := pg.AccountCountMatching(withAccountQuery(ctx, combined), combined.Search, combined.Status); err != nil || count != 1 {
		t.Fatal("combined count failed", count, err)
	}
	if data, err := pg.ConsoleAccounts(ctx, combined); err != nil || len(data["items"].([]map[string]any)) != 1 {
		t.Fatal("combined list failed", err)
	}

	for _, endpoint := range []string{"/admin/accounts", "/admin/accounts/count", "/admin/accounts/export"} {
		w := requestJSON(t, h, "GET", endpoint+"?credentials_complete=invalid", "", c.AdminKey)
		if w.Code != 400 {
			t.Fatal("invalid GET filter accepted", endpoint, w.Code)
		}
	}
	for _, endpoint := range []string{"verify", "refresh-token", "delete", "move-group", "routing", "enabled"} {
		w := requestJSON(t, h, "POST", "/admin/accounts/"+endpoint, `{"all_matching":true,"credentials_complete":"invalid"}`, c.AdminKey)
		if w.Code != 400 {
			t.Fatal("invalid bulk filter accepted", endpoint, w.Code)
		}
	}

	jobCall := func(endpoint string, payload map[string]any) adminJob {
		t.Helper()
		payload["credentials_complete"] = "true"
		w := requestJSON(t, h, "POST", "/admin/accounts/"+endpoint, string(compactJSON(payload)), c.AdminKey)
		if w.Code != 202 {
			t.Fatalf("%s: %d %s", endpoint, w.Code, w.Body.String())
		}
		var job adminJob
		if err := json.Unmarshal(w.Body.Bytes(), &job); err != nil {
			t.Fatal(err)
		}
		job = waitImportJob(t, pg, job.ID, 5*time.Second)
		if job.Status != "completed" || job.Total != 2 || job.Processed != 2 {
			t.Fatal("bulk operation ignored filter", endpoint, job)
		}
		return job
	}
	// all:true must honor the new filter too; no real accounts or upstream requests.
	if j := jobCall("verify", map[string]any{"all": true}); j.Succeeded != 2 || m.me.Load() != 2 {
		t.Fatal("quota refresh escaped filter", j)
	}
	if j := jobCall("refresh-token", map[string]any{"all_matching": true}); j.Failed != 2 {
		t.Fatal("AT refresh escaped filter", j)
	}
	if j := jobCall("enabled", map[string]any{"all_matching": true, "enabled": false}); j.Succeeded != 2 {
		t.Fatal(j)
	}
	if j := jobCall("enabled", map[string]any{"all_matching": true, "enabled": true}); j.Succeeded != 2 {
		t.Fatal(j)
	}
	if j := jobCall("routing", map[string]any{"all_matching": true, "target_plan": "plus"}); j.Succeeded != 2 {
		t.Fatal(j)
	}
	for i, a := range accounts {
		live, ok := pool.Get(a.ID)
		if !ok || !live.Enabled || (i < 2 && live.Plan != "plus") || (i >= 2 && live.Plan != "free") {
			t.Fatal("bulk update changed wrong account", a.ID)
		}
	}
	const group = "credential-filter-target"
	if _, err := pg.db.Exec(ctx, "INSERT INTO core_account_groups(id,name) VALUES($1,$1) ON CONFLICT DO NOTHING", group); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pg.db.Exec(context.Background(), "DELETE FROM core_accounts WHERE group_id=$1", group)
		pg.db.Exec(context.Background(), "DELETE FROM core_account_groups WHERE id=$1", group)
	})
	if j := jobCall("move-group", map[string]any{"all_matching": true, "target_group_id": group}); j.Succeeded != 2 {
		t.Fatal(j)
	}
	for i, a := range accounts {
		live, _ := pool.Get(a.ID)
		if (i < 2) != (live.GroupID == group) {
			t.Fatal("group move escaped filter", a.ID)
		}
	}
	if j := jobCall("delete", map[string]any{"all_matching": true}); j.Succeeded != 2 {
		t.Fatal(j)
	}
	if total, err := pg.AccountCount(ctx); err != nil || total != 4 {
		t.Fatal("delete escaped filter", total, err)
	}
}
