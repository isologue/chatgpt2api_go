package core

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

// parseAccounts keeps file and pasted-text parsing identical. Parsing never
// performs login requests or includes source credentials in an error response.
func (in *passwordLoginRequest) parseAccounts() error {
	count := 0
	if len(in.Accounts) > 0 {
		count++
	}
	if len(in.IDs) > 0 {
		count++
	}
	if in.AccountsText != nil {
		count++
	}
	if count != 1 {
		return Err(400, "invalid_login_accounts", "accounts、accounts_text 与 ids 必须且只能填写一项")
	}
	in.Route = strings.ToLower(strings.TrimSpace(in.Route))
	if in.Route != "" && in.Route != "web" && in.Route != "codex" {
		return Err(400, "password_login_route_unsupported", "账号密码自动登录仅支持 Web 或 Codex 线路")
	}
	if len(in.IDs) > 0 && in.Route != "" {
		return Err(400, "invalid_login_options", "重试保留原授权线路；切换线路请重新提交账号密码")
	}
	if in.AccountsText != nil {
		accounts, err := parsePasswordLoginText(*in.AccountsText, in.SourceFilename)
		if err != nil {
			return err
		}
		in.Accounts = accounts
	}
	if in.Route != "" {
		for i := range in.Accounts {
			in.Accounts[i].Route = in.Route
		}
	}
	return nil
}

func parsePasswordLoginText(text, filename string) ([]passwordLoginInput, error) {
	if !utf8.ValidString(text) {
		return nil, Err(400, "invalid_login_text", "请使用 UTF-8 编码的 JSON 或 TXT 文件")
	}
	text = strings.TrimPrefix(text, "\ufeff")
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil, Err(400, "invalid_login_accounts", "请选择文件或粘贴 JSON / TXT 账号数据")
	}
	if strings.HasPrefix(trimmed, "[") || strings.HasPrefix(trimmed, "{") {
		var accounts []passwordLoginInput
		var err error
		if trimmed[0] == '[' {
			err = json.Unmarshal([]byte(trimmed), &accounts)
		} else {
			var fields map[string]json.RawMessage
			err = json.Unmarshal([]byte(trimmed), &fields)
			if err == nil {
				if raw, ok := fields["accounts"]; ok {
					err = json.Unmarshal(raw, &accounts)
				} else {
					var account passwordLoginInput
					err = json.Unmarshal([]byte(trimmed), &account)
					if err == nil {
						accounts = []passwordLoginInput{account}
					}
				}
			}
		}
		if err != nil {
			return nil, Err(400, "invalid_json", "账号 JSON 格式无效，请使用账号数组、accounts 数组对象或单个账号对象")
		}
		if len(accounts) == 0 {
			return nil, Err(400, "invalid_login_accounts", "没有可导入的账号数据")
		}
		return accounts, nil
	}
	var accounts []passwordLoginInput
	seen := map[string]bool{}
	// Split lines rather than Scanner so valid fields do not inherit its 64 KiB
	// token limit. Request size is bounded before this parser is called.
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSuffix(line, "\r")
		label := strings.TrimSpace(line)
		if label == "" {
			continue
		}
		columns := strings.Split(line, "----")
		if len(accounts) == 0 && passwordLoginTextHeader(label, columns) {
			continue
		}
		lineError := func(code, message string) ([]passwordLoginInput, error) {
			return nil, Err(400, code, fmt.Sprintf("第 %d 行：%s", i+1, message))
		}
		if len(columns) < 2 {
			return lineError("invalid_login_text", "TXT 账号需要使用 ---- 分隔邮箱、密码及可选的 2FA 密钥")
		}
		in := passwordLoginInput{Email: columns[0], Password: columns[1]}
		if len(columns) >= 3 {
			in.TOTPSecret = columns[2]
		}
		if err := normalizePasswordLogin(&in); err != nil {
			e := AsError(err)
			return lineError(e.Code, e.Message)
		}
		if seen[in.Email] {
			return lineError("duplicate_login_email", "同一批次不能重复提交同一邮箱")
		}
		seen[in.Email] = true
		source := map[string]any{
			"format": "password_txt", "line_number": i + 1, "raw_line": line,
		}
		if filename != "" {
			source["filename"] = filename
		}
		if len(columns) > 3 {
			source["extra_columns"] = columns[3:]
		}
		in.SourceRecord = compactJSON(source)
		accounts = append(accounts, in)
	}
	if len(accounts) == 0 {
		return nil, Err(400, "invalid_login_accounts", "没有可导入的账号数据")
	}
	return accounts, nil
}

func passwordLoginTextHeader(label string, columns []string) bool {
	if label == "卡密导出" {
		return true
	}
	if len(columns) < 2 {
		return false
	}
	email := strings.ToLower(strings.TrimSpace(columns[0]))
	password := strings.ToLower(strings.TrimSpace(columns[1]))
	return (email == "账号" || email == "邮箱" || email == "email" || email == "account") &&
		(password == "密码" || password == "password")
}
