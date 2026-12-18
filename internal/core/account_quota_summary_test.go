package core

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestConsoleAccountQuotaSummary(t *testing.T) {
	c := testConfig(t)
	s := &consoleTestStore{memoryStore: newMemoryStore()}
	h := NewHandler(&Engine{Config: c, Store: s, Pool: NewPool(nil, 1)})
	w := requestJSON(t, h, "GET", "/admin/accounts/summary?q=fixture&group_id=group-a&status=disabled&route=codex&plan=pro&credentials_complete=true&imported_from=2026-12-01&imported_to=2026-12-16", "", c.AdminKey)
	if w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	if q := s.query; q.Search != "fixture" || q.GroupID != "group-a" || q.Status != "disabled" || q.Route != "codex" || q.Plan != "pro" || q.CredentialsComplete != "true" || q.ImportedFrom == nil || q.ImportedTo == nil {
		t.Fatal("summary lost filters", q)
	}
	var summary accountQuotaSummary
	if err := json.Unmarshal(w.Body.Bytes(), &summary); err != nil || summary.TotalAccounts != 3 || summary.QuotaTotal != 7 || summary.QuotaKnownAccounts != 2 || summary.QuotaUnknownAccounts != 1 {
		t.Fatal("summary response invalid", err)
	}
	for _, query := range []string{"credentials_complete=bad", "route=bad", "plan=bad", "imported_from=bad"} {
		if w := requestJSON(t, h, "GET", "/admin/accounts/summary?"+query, "", c.AdminKey); w.Code != 400 {
			t.Fatal("summary accepted invalid query", query, w.Code)
		}
	}
}

func TestPostgresAccountQuotaSummary(t *testing.T) {
	pg, ctx := accountTestDB(t)
	accounts := testAccounts(8)
	quotas := []float64{2, 20, 0, 0, 5, -1, 2.5, 0}
	const group = "quota-summary-other"
	if _, err := pg.db.Exec(ctx, "INSERT INTO core_account_groups(id,name) VALUES($1,$1) ON CONFLICT DO NOTHING", group); err != nil {
		t.Fatal(err)
	}
	for i := range accounts {
		a := &accounts[i]
		a.Route, a.Plan = "web", "free"
		a.Quota = &quotas[i]
	}
	accounts[2].Quota, accounts[7].Quota = nil, nil
	accounts[4].Enabled = false
	accounts[6].Route, accounts[6].Plan, accounts[6].GroupID = "codex", "pro", group
	accounts[0].Extra = map[string]json.RawMessage{"password": compactJSON("fixture-password"), "totp_secret": compactJSON("fixture-totp")}
	accounts[1].Extra = map[string]json.RawMessage{"password_enc": compactJSON("fixture-password-enc"), "totp_secret_enc": compactJSON("fixture-totp-enc")}
	if _, err := pg.InsertManagedAccounts(ctx, accounts); err != nil {
		t.Fatal(err)
	}
	// GroupID is a separate database column, and ordinary imports default to ungrouped.
	if _, err := pg.db.Exec(ctx, "UPDATE core_accounts SET group_id=$2 WHERE id=$1", accounts[6].ID, group); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.db.Exec(ctx, "UPDATE core_accounts SET imported_at='2026-12-15T12:00:00Z'"); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.db.Exec(ctx, "UPDATE core_accounts SET imported_at='2026-11-01T12:00:00Z' WHERE id=$1", accounts[6].ID); err != nil {
		t.Fatal(err)
	}
	// accountTestDB truncates accounts during cleanup. Remove the auxiliary group afterwards.
	t.Cleanup(func() {
		pg.db.Exec(ctx, "DELETE FROM core_accounts WHERE group_id=$1", group)
		pg.db.Exec(ctx, "DELETE FROM core_account_groups WHERE id=$1", group)
	})
	c := testConfig(t)
	h := NewHandler(&Engine{Config: c, Store: pg, Pool: NewPool(accounts, 1)})
	for _, tc := range []struct {
		name, query                                      string
		total, known, unknown, available, availableKnown int64
		quota, availableQuota                            float64
	}{
		{"all", "", 8, 5, 3, 4, 3, 29.5, 24.5},
		{"enabled", "status=enabled", 7, 4, 3, 4, 3, 24.5, 24.5},
		{"disabled", "status=disabled", 1, 1, 0, 0, 0, 5, 0},
		{"available", "status=available", 4, 3, 1, 4, 3, 24.5, 24.5},
		{"group", "group_id=ungrouped", 7, 4, 3, 4, 2, 27, 22},
		{"other group", "group_id=" + group, 1, 1, 0, 1, 1, 2.5, 2.5},
		{"route", "route=codex", 1, 1, 0, 1, 1, 2.5, 2.5},
		{"plan", "plan=pro", 1, 1, 0, 1, 1, 2.5, 2.5},
		{"complete credentials", "credentials_complete=true", 2, 2, 0, 2, 2, 22, 22},
		{"incomplete credentials", "credentials_complete=false", 6, 3, 3, 3, 1, 7.5, 2.5},
		{"import date", "imported_from=2026-12-15&imported_to=2026-12-15", 7, 4, 3, 4, 3, 27, 22},
		{"search", "q=" + url.QueryEscape(accounts[1].Email), 1, 1, 0, 1, 1, 20, 20},
		{"unknown", "q=" + url.QueryEscape(accounts[2].Email), 1, 0, 1, 1, 0, 0, 0},
		{"zero", "q=" + url.QueryEscape(accounts[3].Email), 1, 1, 0, 0, 0, 0, 0},
		{"empty", "q=does-not-match", 0, 0, 0, 0, 0, 0, 0},
		{"combined", "group_id=ungrouped&status=enabled&route=web&plan=free&credentials_complete=true&imported_from=2026-12-15&imported_to=2026-12-15", 2, 2, 0, 2, 2, 22, 22},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := requestJSON(t, h, "GET", "/admin/accounts/summary?"+tc.query, "", c.AdminKey)
			if w.Code != 200 {
				t.Fatal(w.Code, w.Body.String())
			}
			var summary accountQuotaSummary
			if err := json.Unmarshal(w.Body.Bytes(), &summary); err != nil {
				t.Fatal(err)
			}
			if summary.TotalAccounts != tc.total || summary.QuotaKnownAccounts != tc.known || summary.QuotaUnknownAccounts != tc.unknown || summary.AvailableAccounts != tc.available || summary.AvailableQuotaKnownCount != tc.availableKnown || math.Abs(summary.QuotaTotal-tc.quota) > 0.000001 || math.Abs(summary.AvailableQuotaTotal-tc.availableQuota) > 0.000001 || summary.UpdatedAt.IsZero() {
				t.Fatalf("summary %+v; expected total=%d quota=%v available=%d available_quota=%v", summary, tc.total, tc.quota, tc.available, tc.availableQuota)
			}
			q, err := readConsoleQuery(httptest.NewRequest("GET", "/admin/accounts?"+tc.query+"&limit=1", nil))
			if err != nil {
				t.Fatal(err)
			}
			var listed int64
			for page := 0; page <= len(accounts); page++ {
				result, err := pg.ConsoleAccounts(ctx, q)
				if err != nil {
					t.Fatal(err)
				}
				listed += int64(len(result["items"].([]map[string]any)))
				q.Cursor = result["next_cursor"].(string)
				if q.Cursor == "" {
					break
				}
			}
			count, err := pg.AccountCountMatching(withAccountQuery(ctx, q), q.Search, q.Status)
			if err != nil || int64(count) != tc.total || listed != tc.total {
				t.Fatal("summary differs from filtered list/count", listed, count, err)
			}
			q.Sort, q.Order, q.Cursor, q.Limit = "score", "desc", "ignored-by-summary", 1
			other, err := pg.AccountQuotaSummary(ctx, q)
			if err != nil || other.QuotaTotal != summary.QuotaTotal || other.AvailableQuotaTotal != summary.AvailableQuotaTotal || other.TotalAccounts != summary.TotalAccounts {
				t.Fatal("summary changed with pagination/sort", other, err)
			}
		})
	}
	if w := requestJSON(t, h, "GET", "/admin/accounts/summary?status=failed", "", c.AdminKey); w.Code != 400 {
		t.Fatal("accepted non-account status")
	}
	// A newly saved snapshot is visible on the next summary request; no stale process cache.
	if _, err := pg.db.Exec(ctx, `UPDATE core_accounts SET data=jsonb_set(data,'{quota}','9') WHERE id=$1`, accounts[0].ID); err != nil {
		t.Fatal(err)
	}
	if fresh, err := pg.AccountQuotaSummary(ctx, consoleQuery{Search: accounts[0].Email}); err != nil || fresh.QuotaTotal != 9 || fresh.AvailableQuotaTotal != 9 {
		t.Fatal("summary did not refresh", fresh, err)
	}
	for _, raw := range []string{`"bad"`, `{}`, `false`, `-2`, `null`} {
		if _, err := pg.db.Exec(ctx, `UPDATE core_accounts SET data=jsonb_set(data,'{quota}',$2::jsonb) WHERE id=$1`, accounts[0].ID, raw); err != nil {
			t.Fatal(err)
		}
		got, err := pg.AccountQuotaSummary(ctx, consoleQuery{Search: accounts[0].Email})
		if err != nil || got.QuotaKnownAccounts != 0 || got.QuotaUnknownAccounts != 1 || got.QuotaTotal != 0 {
			t.Fatal("invalid quota counted as real zero", got, err)
		}
	}
}
