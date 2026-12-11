package core

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

// Preview never authenticates accounts, writes account/job rows, or returns
// credentials. Token import walks the same disk-backed parser as real import.
type accountImportPreview struct {
	Total          int                  `json:"total"`
	Valid          int                  `json:"valid"`
	Invalid        int                  `json:"invalid"`
	Routes         map[string]int       `json:"routes"`
	Formats        map[string]int       `json:"formats"`
	SuggestedRoute string               `json:"suggested_route"`
	Errors         []importPreviewError `json:"errors"`
}
type importPreviewError struct {
	Index   int    `json:"index"`
	Message string `json:"message"`
}

func newImportPreview() accountImportPreview {
	return accountImportPreview{Routes: map[string]int{"web": 0, "codex": 0}, Formats: map[string]int{}, Errors: []importPreviewError{}, SuggestedRoute: "auto"}
}
func (p *accountImportPreview) finish() {
	if p.Routes["web"] > 0 && p.Routes["codex"] == 0 {
		p.SuggestedRoute = "web"
	}
	if p.Routes["codex"] > 0 && p.Routes["web"] == 0 {
		p.SuggestedRoute = "codex"
	}
}
func (p *accountImportPreview) invalidRow(index int, message string) {
	p.Invalid++
	if len(p.Errors) < 20 {
		p.Errors = append(p.Errors, importPreviewError{Index: index, Message: message})
	}
}
func importRouteOverride(value string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" || value == "auto" {
		return "", nil
	}
	if value == "web" || value == "codex" {
		return value, nil
	}
	return "", Err(400, "invalid_route", "导入线路仅支持自动识别、Web 或 Codex")
}
func inspectAccountImport(r *http.Request, limit int64) (accountImportPreview, error) {
	p := newImportPreview()
	f, err := prepareAccountImport(r, limit)
	if err != nil {
		return p, err
	}
	defer f.Close()
	_, _, err = scanAccountDocument(f.file, func(raw json.RawMessage) error {
		if err := r.Context().Err(); err != nil {
			return err
		}
		p.Total++
		account, err := parseAccountRow(raw, f.meta)
		if err != nil {
			p.invalidRow(p.Total, err.Error())
			return nil
		}
		p.Valid++
		p.Routes[account.Route]++
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(raw, &fields)
		format := "账号 JSON"
		if len(fields["credentials"]) > 0 {
			format = "Sub2API"
		} else {
			var typ string
			_ = json.Unmarshal(fields["type"], &typ)
			if typ == "codex" {
				format = "CPA / Codex JSON"
			}
		}
		p.Formats[format]++
		return nil
	})
	p.finish()
	return p, err
}
func (a *API) previewAccountImport(w http.ResponseWriter, r *http.Request) {
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(5 * time.Minute))
	p, err := inspectAccountImport(r, a.Engine.CurrentConfig().importLimit())
	if err != nil {
		sendError(w, AsError(err))
		return
	}
	sendJSON(w, 200, p)
}
func readPasswordLoginRequest(w http.ResponseWriter, r *http.Request, limit int64) (passwordLoginRequest, error) {
	var in passwordLoginRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	decodeError := func(err error) error {
		var oversized *http.MaxBytesError
		if errors.As(err, &oversized) {
			return Err(413, "import_too_large", "导入文件超过配置的大小上限")
		}
		return Err(400, "invalid_json", "请提交包含 accounts、accounts_text 或 ids 的单个 JSON 对象")
	}
	if err := decoder.Decode(&in); err != nil {
		return in, decodeError(err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return in, decodeError(err)
	}
	return in, in.parseAccounts()
}
func (a *API) previewPasswordLogin(w http.ResponseWriter, r *http.Request) {
	in, err := readPasswordLoginRequest(w, r, a.Engine.CurrentConfig().importLimit())
	if err != nil {
		sendError(w, AsError(err))
		return
	}
	if len(in.IDs) > 0 {
		sendError(w, Err(400, "invalid_login_accounts", "预览需要账号内容，不支持登录记录 ID"))
		return
	}
	p := newImportPreview()
	seen := map[string]bool{}
	for i := range in.Accounts {
		p.Total++
		item := &in.Accounts[i]
		if err := normalizePasswordLogin(item); err != nil {
			p.invalidRow(p.Total, AsError(err).Message)
			continue
		}
		key := item.Email + "\x00" + item.Route
		if seen[key] {
			p.invalidRow(p.Total, "同一批次不能重复提交同一邮箱和线路")
			continue
		}
		seen[key] = true
		p.Valid++
		p.Routes[item.Route]++
	}
	p.Formats["账号密码 JSON / TXT"] = p.Total
	p.finish()
	sendJSON(w, 200, p)
}
