package core

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestPostgresAccountCredentialPresence(t *testing.T) {
	pg, ctx := accountTestDB(t)
	cases := []struct {
		name           string
		fields         map[string]any
		password, totp bool
	}{
		{"both", map[string]any{"password": "private-password-value", "totp_secret": "private-totp-value"}, true, true},
		{"password only", map[string]any{"password": "private-password-only"}, true, false},
		{"totp only", map[string]any{"totp_secret": "private-totp-only"}, false, true},
		{"missing", nil, false, false},
		{"empty", map[string]any{"password": "", "totp_secret": " \t\r\n"}, false, false},
		{"null", map[string]any{"password": nil, "totp_secret": nil}, false, false},
		{"wrong types", map[string]any{"password": false, "totp_secret": []string{"not-a-secret"}, "password_enc": 123, "totp_secret_enc": map[string]any{"bad": true}}, false, false},
		{"encrypted", map[string]any{"password_enc": "private-password-ciphertext", "totp_secret_enc": "private-totp-ciphertext"}, true, true},
		{"legacy nested extra credentials", map[string]any{"extra": map[string]any{"password": "nested-password", "totp_secret": "nested-totp"}}, true, true},
		{"empty encrypted", map[string]any{"password_enc": " \t\r\n", "totp_secret_enc": nil}, false, false},
		{"mfa flag without secret", map[string]any{"mfa_enabled": true}, false, false},
		{"metadata only", map[string]any{"source_record": map[string]any{"password": "nested-private-password", "totp_secret": "nested-private-totp"}}, false, false},
		{"untrusted presence flags", map[string]any{"has_password": true, "has_totp": true}, false, false},
	}
	accounts := testAccounts(len(cases))
	want := map[string][2]bool{}
	for i, tc := range cases {
		accounts[i].ID = fmt.Sprintf("presence-%02d", i)
		accounts[i].RefreshToken = "private-refresh-token"
		accounts[i].Extra = map[string]json.RawMessage{}
		for key, value := range tc.fields {
			accounts[i].Extra[key] = compactJSON(value)
		}
		want[accounts[i].ID] = [2]bool{tc.password, tc.totp}
	}
	if _, err := pg.InsertManagedAccounts(ctx, accounts); err != nil {
		t.Fatal(err)
	}
	c := testConfig(t)
	e := &Engine{Config: c, Store: pg, Pool: NewPool(accounts, 1)}
	h := NewHandler(e)
	seen := map[string]bool{}
	cursor := ""
	for pages := 0; pages < len(cases); pages++ {
		w := requestJSON(t, h, http.MethodGet, "/admin/accounts?limit=3&cursor="+url.QueryEscape(cursor), "", c.AdminKey)
		if w.Code != http.StatusOK {
			t.Fatalf("account listing failed: %d %s", w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "private-") {
			t.Fatal("account listing leaked credential contents")
		}
		var data struct {
			Items []map[string]any `json:"items"`
			Next  string           `json:"next_cursor"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil {
			t.Fatal(err)
		}
		for _, item := range data.Items {
			id := item["id"].(string)
			expected, ok := want[id]
			if !ok || seen[id] {
				t.Fatalf("unexpected or duplicated account %s", id)
			}
			seen[id] = true
			if item["has_password"] != expected[0] || item["has_totp"] != expected[1] {
				t.Fatalf("%s: has_password=%v has_totp=%v; want %v", id, item["has_password"], item["has_totp"], expected)
			}
			for _, key := range []string{"password", "totp_secret", "password_enc", "totp_secret_enc", "access_token", "refresh_token", "source_record"} {
				if _, ok := item[key]; ok {
					t.Fatalf("listing returned private field %s", key)
				}
			}
		}
		cursor = data.Next
		if cursor == "" {
			break
		}
	}
	if len(seen) != len(cases) {
		t.Fatalf("listing returned %d accounts, want %d", len(seen), len(cases))
	}
}
