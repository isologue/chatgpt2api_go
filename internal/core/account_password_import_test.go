package core

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestPasswordLoginTextImport(t *testing.T) {
	secret := "JBSWY3DPEHPK3PXP"
	row := " USER@example.invalid ---- password with spaces ----" + strings.ToLower(secret) + "----未知值----  keep  "
	text := "\ufeff卡密导出\r\n账号----密码----AT\r\n\r\n" + row + "\r\nsecond@example.invalid----second-password\r\n"
	accounts, err := parsePasswordLoginText(text, "export.txt")
	if err != nil {
		t.Fatal(err)
	}
	if len(accounts) != 2 {
		t.Fatalf("got %d records", len(accounts))
	}
	first := accounts[0]
	if first.Email != "user@example.invalid" || first.Password != " password with spaces " || first.TOTPSecret != secret || first.Route != "codex" {
		t.Fatal("TXT fields normalized incorrectly")
	}
	var source struct {
		Format       string   `json:"format"`
		Filename     string   `json:"filename"`
		LineNumber   int      `json:"line_number"`
		RawLine      string   `json:"raw_line"`
		ExtraColumns []string `json:"extra_columns"`
	}
	if err := json.Unmarshal(first.SourceRecord, &source); err != nil {
		t.Fatal(err)
	}
	if source.Format != "password_txt" || source.Filename != "export.txt" || source.LineNumber != 4 || source.RawLine != row || len(source.ExtraColumns) != 2 || source.ExtraColumns[0] != "未知值" || source.ExtraColumns[1] != "  keep  " {
		t.Fatal("original TXT metadata was not preserved")
	}
	if accounts[1].TOTPSecret != "" {
		t.Fatal("optional 2FA was invented")
	}
	// Source metadata and secrets must survive the staging JSON round trip.
	var staged passwordLoginInput
	if err = json.Unmarshal(compactJSON(first), &staged); err != nil || string(staged.SourceRecord) != string(first.SourceRecord) || staged.Password != first.Password {
		t.Fatal("staging lost source data", err)
	}
	// Long source rows must not hit bufio.Scanner's default token ceiling.
	accounts, err = parsePasswordLoginText("long@example.invalid----password----"+secret+"----"+strings.Repeat("x", 70000), "")
	if err != nil || len(accounts) != 1 {
		t.Fatal("long extra column rejected", err)
	}
}

func TestPasswordLoginTextRejectsMalformedRows(t *testing.T) {
	for _, tc := range []struct{ name, text, code, line string }{
		{"empty", "\ufeff \r\n", "invalid_login_accounts", ""},
		{"headers-only", "卡密导出\n账号----密码----AT", "invalid_login_accounts", ""},
		{"separator", "卡密导出\nnot-a-valid-row-private-password", "invalid_login_text", "第 2 行"},
		{"email", "bad-email----private-password", "invalid_email", "第 1 行"},
		{"password", "user@example.invalid----", "invalid_password", "第 1 行"},
		{"totp", "user@example.invalid----private-password----private-2fa", "invalid_totp_secret", "第 1 行"},
		{"duplicate", "user@example.invalid----private-password\nUSER@example.invalid----private-password", "duplicate_login_email", "第 2 行"},
		{"later-header", "user@example.invalid----private-password\n账号----密码----AT", "invalid_email", "第 2 行"},
		{"malformed-json", `[{"email":"user@example.invalid","password":"private-password"}`, "invalid_json", ""},
		{"empty-json", `{"accounts":[]}`, "invalid_login_accounts", ""},
		{"encoding", string([]byte{0xff}), "invalid_login_text", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			accounts, err := parsePasswordLoginText(tc.text, "private-filename")
			if err == nil || accounts != nil {
				t.Fatal("malformed input accepted")
			}
			e := AsError(err)
			if e.Code != tc.code || !strings.Contains(e.Message, tc.line) {
				t.Fatal(e.Code, e.Message)
			}
			for _, secret := range []string{"private-password", "private-2fa", "private-filename"} {
				if strings.Contains(e.Message, secret) {
					t.Fatal("error leaked input credentials")
				}
			}
		})
	}
}

func TestPasswordLoginRequestTextFormats(t *testing.T) {
	row := `{"email":"user@example.invalid","password":" pass "}`
	for _, text := range []string{row, "[" + row + "]", `{"accounts":[` + row + `]}`, "\ufeff[" + row + "]"} {
		in := passwordLoginRequest{AccountsText: &text}
		if err := in.parseAccounts(); err != nil || len(in.Accounts) != 1 || in.Accounts[0].Password != " pass " {
			t.Fatal("JSON compatibility broken", err)
		}
	}
	text := "user@example.invalid---- pass "
	for _, in := range []passwordLoginRequest{
		{}, {AccountsText: &text, IDs: []string{"login_example"}},
		{AccountsText: &text, Accounts: []passwordLoginInput{{Email: "other@example.invalid"}}},
		{Accounts: []passwordLoginInput{{Email: "other@example.invalid"}}, IDs: []string{"login_example"}},
	} {
		if err := in.parseAccounts(); err == nil || AsError(err).Code != "invalid_login_accounts" {
			t.Fatal("ambiguous inputs accepted")
		}
	}
	in := passwordLoginRequest{AccountsText: &text, SourceFilename: "export.txt"}
	if err := in.parseAccounts(); err != nil || len(in.Accounts) != 1 || in.Accounts[0].Password != " pass " {
		t.Fatal("TXT request failed", err)
	}
}

// Optional read-only check: parsing a supplied export never starts login or
// writes to a database. Only the count is printed, never the credentials.
func TestPasswordLoginImportFile(t *testing.T) {
	path := os.Getenv("CORE_TEST_LOGIN_IMPORT_FILE")
	if path == "" {
		t.Skip("requires CORE_TEST_LOGIN_IMPORT_FILE for a read-only parsing check")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("cannot read import fixture")
	}
	accounts, err := parsePasswordLoginText(string(raw), "export.txt")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("parsed %d accounts; no login requests or database writes", len(accounts))
}

func TestPasswordLoginRouteSelection(t *testing.T) {
	for _, route := range []string{"web", "codex"} {
		t.Run(route, func(t *testing.T) {
			text := "user@example.invalid---- pass "
			in := passwordLoginRequest{AccountsText: &text, Route: " " + strings.ToUpper(route) + " "}
			if err := in.parseAccounts(); err != nil {
				t.Fatal(err)
			}
			if err := normalizePasswordLogin(&in.Accounts[0]); err != nil {
				t.Fatal(err)
			}
			if in.Accounts[0].Route != route || in.Accounts[0].Password != " pass " {
				t.Fatal("TXT route override failed")
			}
			jsonText := `{"email":"user@example.invalid","password":"pass","route":"codex"}`
			in = passwordLoginRequest{AccountsText: &jsonText, Route: route}
			if err := in.parseAccounts(); err != nil || in.Accounts[0].Route != route {
				t.Fatal("JSON route override failed", err)
			}
		})
	}
	in := passwordLoginRequest{Accounts: []passwordLoginInput{{Email: "one@example.invalid", Password: "pass", Route: "web"}, {Email: "two@example.invalid", Password: "pass", Route: "codex"}}}
	if err := in.parseAccounts(); err != nil || in.Accounts[0].Route != "web" || in.Accounts[1].Route != "codex" {
		t.Fatal("per-account routes lost", err)
	}
	for _, invalid := range []passwordLoginRequest{
		{IDs: []string{"login_fixture"}, Route: "web"},
		{Accounts: []passwordLoginInput{{Email: "user@example.invalid", Password: "pass"}}, Route: "other"},
	} {
		if err := invalid.parseAccounts(); err == nil {
			t.Fatal("invalid route or retry route change accepted")
		}
	}
}
