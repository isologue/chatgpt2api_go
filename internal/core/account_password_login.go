package core

// Existing-account Web/Codex login. This is a login-only state machine: it never
// creates accounts, changes passwords, enrolls MFA or consumes an old RT.
import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/mail"
	"net/url"
	"strings"
	"time"

	http "github.com/bogdanfinn/fhttp"
	"github.com/google/uuid"
)

type passwordLoginInput struct {
	Email        string          `json:"email"`
	Password     string          `json:"password"`
	TOTPSecret   string          `json:"totp_secret,omitempty"`
	Route        string          `json:"route,omitempty"`
	GroupID      string          `json:"group_id,omitempty"`
	SourceRecord json.RawMessage `json:"source_record,omitempty"`
}

func normalizePasswordLogin(in *passwordLoginInput) error {
	in.Email = strings.ToLower(strings.TrimSpace(in.Email))
	email, err := mail.ParseAddress(in.Email)
	if err != nil || email.Address != in.Email || len(in.Email) > 320 {
		return Err(400, "invalid_email", "请输入有效的账号邮箱")
	}
	if in.Password == "" || len(in.Password) > 4096 {
		return Err(400, "invalid_password", "账号密码不能为空，且不能超过 4096 字节")
	}
	in.Route = strings.ToLower(strings.TrimSpace(in.Route))
	if in.Route == "" {
		in.Route = "codex"
	}
	if in.Route != "codex" && in.Route != "web" {
		return Err(400, "password_login_route_unsupported", "账号密码自动登录仅支持 Web 或 Codex 线路")
	}
	if in.GroupID == "" {
		in.GroupID = defaultAccountGroup
	}
	if len(in.GroupID) > 256 {
		return Err(400, "invalid_group", "目标分组无效")
	}
	if strings.HasPrefix(strings.ToLower(in.TOTPSecret), "otpauth://") {
		u, e := url.Parse(in.TOTPSecret)
		if e != nil || u.Host != "totp" {
			return Err(400, "invalid_totp_secret", "仅支持 TOTP 验证器密钥")
		}
		q := u.Query()
		if q.Get("algorithm") != "" && !strings.EqualFold(q.Get("algorithm"), "SHA1") || q.Get("digits") != "" && q.Get("digits") != "6" || q.Get("period") != "" && q.Get("period") != "30" {
			return Err(400, "invalid_totp_secret", "仅支持 SHA1、6 位、30 秒的 TOTP")
		}
		in.TOTPSecret = q.Get("secret")
	}
	in.TOTPSecret = strings.ToUpper(strings.TrimRight(strings.Join(strings.Fields(in.TOTPSecret), ""), "="))
	if len(in.TOTPSecret) > 1024 {
		return Err(400, "invalid_totp_secret", "2FA 密钥过长")
	}
	if in.TOTPSecret != "" {
		if _, err := loginTOTP(in.TOTPSecret, time.Now()); err != nil {
			return err
		}
	}
	return nil
}
func loginTOTP(secret string, now time.Time) (string, error) {
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	if err != nil || len(key) < 10 {
		return "", Err(400, "invalid_totp_secret", "2FA 需要有效的 Base32 长期密钥，不是临时 6 位验证码")
	}
	var counter [8]byte
	binary.BigEndian.PutUint64(counter[:], uint64(now.Unix()/30))
	h := hmac.New(sha1.New, key)
	h.Write(counter[:])
	sum := h.Sum(nil)
	off := sum[len(sum)-1] & 15
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(sum[off:off+4])&0x7fffffff)%1000000), nil
}

type passwordLoginClient struct {
	s            *session
	oauth        *accountOAuthSession
	origin       string
	sentinel, so string
	sdk          []byte
	// Tests replace only the token generator, never the HTTP state machine.
	sentinelToken func(context.Context, string) (string, string, error)
}

func (p *passwordLoginClient) resolve(target string) (*url.URL, error) {
	base, _ := url.Parse(p.origin)
	u, err := url.Parse(target)
	if err != nil {
		return nil, Err(502, "login_invalid_redirect", "上游返回了无效的登录跳转地址")
	}
	u = base.ResolveReference(u)
	if u.User != nil || u.Fragment != "" {
		return nil, Err(502, "login_invalid_redirect", "上游返回了无效的登录跳转地址")
	}
	callback, _ := url.Parse(p.oauth.Provider.RedirectURI)
	if u.Scheme == callback.Scheme && strings.EqualFold(u.Host, callback.Host) && u.Path == callback.Path {
		return u, nil
	}
	if u.Scheme != base.Scheme || !strings.EqualFold(u.Host, base.Host) {
		return nil, Err(502, "login_redirect_blocked", "上游登录跳转到未知站点，已停止")
	}
	return u, nil
}
func (p *passwordLoginClient) request(ctx context.Context, method, target string, payload any) ([]byte, http.Header, int, error) {
	u, err := p.resolve(target)
	if err != nil {
		return nil, nil, 0, err
	}
	callback, _ := url.Parse(p.oauth.Provider.RedirectURI)
	if u.Host == callback.Host && u.Path == callback.Path {
		return nil, nil, 0, Err(502, "login_invalid_redirect", "回调地址只用于兑换授权码，不能发起请求")
	}
	var body io.Reader
	if payload != nil {
		body = strings.NewReader(string(compactJSON(payload)))
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, nil, 0, err
	}
	req.Header.Set("User-Agent", p.s.a.UserAgent)
	req.Header.Set("Accept", "application/json, text/html;q=0.9, */*;q=0.8")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	referer := "/log-in"
	switch u.Path {
	case "/api/accounts/password/verify":
		referer = "/log-in/password"
	case "/api/accounts/mfa/verify":
		referer = "/mfa-challenge"
	}
	req.Header.Set("Referer", p.origin+referer)
	req.Header.Set("Origin", p.origin)
	req.Header.Set("Oai-Device-Id", p.s.a.DeviceID)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
		if p.sentinel != "" {
			req.Header.Set("openai-sentinel-token", p.sentinel)
		}
		if p.so != "" {
			req.Header.Set("openai-sentinel-so-token", p.so)
		}
	}
	for _, cookie := range p.s.jar.Cookies(u) {
		req.AddCookie(cookie)
	}
	resp, err := p.s.do(req)
	if err != nil {
		return nil, nil, 0, Err(502, "login_connection_failed", "登录服务连接失败，请检查代理或网络后重试")
	}
	defer resp.Body.Close()
	p.s.jar.SetCookies(u, resp.Cookies())
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (4<<20)+1))
	if err != nil || len(raw) > 4<<20 {
		return nil, nil, 0, Err(502, "login_invalid_response", "读取登录响应失败或响应过大")
	}
	return raw, resp.Header, resp.StatusCode, nil
}
func loginResponse(raw []byte, status int) (map[string]any, error) {
	var data map[string]any
	if status == 429 {
		return nil, Err(429, "login_rate_limited", "上游登录限流，请稍后再试")
	}
	_ = json.Unmarshal(raw, &data)
	if status >= 400 {
		// Never persist raw login responses: they may contain secrets or callbacks.
		code := strings.ToLower(firstNonEmptyString(obj(data["error"])["code"], data["error"]))
		switch code {
		case "invalid_password", "wrong_password", "invalid_credentials":
			return nil, Err(400, "login_password_invalid", "账号或密码错误")
		case "account_deactivated", "account_disabled":
			return nil, Err(400, "login_account_disabled", "上游账号已停用")
		case "invalid_totp_code", "invalid_mfa_code", "mfa_invalid_code", "invalid_code":
			return nil, Err(400, "login_totp_invalid", "2FA 验证失败，请检查密钥和服务器时间")
		case "invalid_state":
			return nil, Err(400, "login_session_invalid", "上游登录会话已失效，请重新登录")
		}
		if status == 403 {
			return nil, Err(403, "login_verification_required", "上游要求额外验证或拒绝当前登录环境，请使用浏览器授权")
		}
		return nil, Err(502, "login_upstream_error", fmt.Sprintf("上游登录失败（HTTP %d），请检查账号或使用浏览器授权", status))
	}
	if data == nil {
		return nil, Err(502, "login_invalid_response", "登录接口未返回 JSON，请使用浏览器授权")
	}
	return data, nil
}
func (p *passwordLoginClient) post(ctx context.Context, path string, body any) (map[string]any, error) {
	raw, _, status, err := p.request(ctx, "POST", path, body)
	if err != nil {
		return nil, err
	}
	return loginResponse(raw, status)
}
func loginNeedsInput(page, next string) error {
	state := strings.ToLower(page + " " + next)
	if strings.Contains(state, "email-verification") || strings.Contains(state, "email_verification") || strings.Contains(state, "email_otp") || strings.Contains(state, "email-otp") {
		return Err(409, "login_email_verification_required", "需要邮箱验证码，请使用浏览器授权完成登录后导入")
	}
	if strings.Contains(state, "phone") {
		return Err(409, "login_phone_verification_required", "需要手机号验证，请使用浏览器授权完成登录后导入")
	}
	if strings.Contains(state, "about-you") || strings.Contains(state, "create-account") || strings.Contains(state, "signup") {
		return Err(409, "login_profile_required", "此账号需要注册或补全资料，自动登录已停止，请使用浏览器授权")
	}
	return nil
}
func (p *passwordLoginClient) follow(ctx context.Context, next string) (string, error) {
	for hops := 0; hops < 16; hops++ {
		u, err := p.resolve(next)
		if err != nil {
			return "", err
		}
		expected, _ := url.Parse(p.oauth.Provider.RedirectURI)
		if u.Scheme == expected.Scheme && u.Host == expected.Host && u.Path == expected.Path {
			q, err := url.ParseQuery(u.RawQuery)
			if err != nil || len(q["state"]) != 1 || !secureEqual(q.Get("state"), p.oauth.State) || len(q["code"]) != 1 || q.Get("code") == "" || q.Get("error") != "" {
				return "", Err(400, "oauth_state_mismatch", "登录回调校验失败，未兑换凭据")
			}
			return q.Get("code"), nil
		}
		if err := loginNeedsInput("", u.Path); err != nil {
			return "", err
		}
		raw, h, status, err := p.request(ctx, "GET", u.String(), nil)
		if err != nil {
			return "", err
		}
		if status >= 300 && status < 400 && h.Get("Location") != "" {
			redirect, e := url.Parse(h.Get("Location"))
			if e != nil {
				return "", Err(502, "login_invalid_redirect", "上游返回了无效的登录跳转地址")
			}
			next = u.ResolveReference(redirect).String()
			continue
		}
		if status >= 400 {
			_, err = loginResponse(raw, status)
			return "", err
		}
		var d map[string]any
		_ = json.Unmarshal(raw, &d)
		if nextURL := str(d["continue_url"]); nextURL != "" {
			next = nextURL
			continue
		}
		// Workspace IDs are taken only from the signed upstream session cookie.
		workspace := p.workspaceID()
		if workspace != "" && (strings.Contains(u.Path, "consent") || strings.Contains(u.Path, "workspace")) {
			d, err = p.post(ctx, "/api/accounts/workspace/select", map[string]any{"workspace_id": workspace})
			if err != nil {
				return "", err
			}
			if nextURL := str(d["continue_url"]); nextURL != "" {
				next = nextURL
				continue
			}
			orgs := array(obj(d["data"])["orgs"])
			if len(orgs) == 1 {
				org := obj(orgs[0])
				body := map[string]any{"org_id": str(org["id"])}
				projects := array(org["projects"])
				if len(projects) == 1 {
					body["project_id"] = str(obj(projects[0])["id"])
				}
				if len(projects) > 1 {
					return "", Err(409, "login_workspace_required", "需要选择组织项目，请使用浏览器授权")
				}
				d, err = p.post(ctx, "/api/accounts/organization/select", body)
				if err != nil {
					return "", err
				}
				if nextURL := str(d["continue_url"]); nextURL != "" {
					next = nextURL
					continue
				}
			}
		}
		return "", Err(409, "login_interactive_required", "登录需要额外交互或未知页面，请使用浏览器授权完成")
	}
	return "", Err(502, "login_redirect_limit", "上游登录跳转次数过多，已停止")
}
func (p *passwordLoginClient) workspaceID() string {
	u, _ := url.Parse(p.origin)
	for _, cookie := range p.s.jar.Cookies(u) {
		if cookie.Name != "oai-client-auth-session" {
			continue
		}
		for _, part := range strings.Split(cookie.Value, ".")[:min(2, len(strings.Split(cookie.Value, ".")))] {
			raw, e := base64.RawURLEncoding.DecodeString(strings.TrimRight(part, "="))
			if e != nil {
				continue
			}
			var d map[string]any
			if json.Unmarshal(raw, &d) != nil {
				continue
			}
			if id := str(d["workspace_id"]); id != "" {
				return id
			}
			ws := array(d["workspaces"])
			if len(ws) == 1 {
				if id := str(obj(ws[0])["id"]); id != "" {
					return id
				}
			}
		}
	}
	return ""
}
func (p *passwordLoginClient) run(ctx context.Context, in passwordLoginInput, authorize string, stage func(string)) (json.RawMessage, error) {
	if in.Route != p.oauth.Route {
		return nil, Err(409, "login_route_mismatch", "授权线路与导入线路不一致，请重新登录")
	}
	// Web authorization, cookies and later requests must share one device ID.
	if in.Route == "web" {
		u, err := p.resolve(authorize)
		if err != nil {
			return nil, err
		}
		q := u.Query()
		q.Set("device_id", p.s.a.DeviceID)
		u.RawQuery = q.Encode()
		authorize = u.String()
	}
	stage("正在建立登录会话")
	// Warm the OAuth session, never following a callback on the network.
	next := authorize
	warmed := false
	for i := 0; i < 12; i++ {
		u, err := p.resolve(next)
		if err != nil {
			return nil, err
		}
		if err = loginNeedsInput("", u.Path); err != nil {
			return nil, err
		}
		raw, h, status, err := p.request(ctx, "GET", u.String(), nil)
		if err != nil {
			return nil, err
		}
		if status >= 400 {
			_, err = loginResponse(raw, status)
			return nil, err
		}
		if status >= 300 && status < 400 && h.Get("Location") != "" {
			redirect, e := url.Parse(h.Get("Location"))
			if e != nil {
				return nil, Err(502, "login_invalid_redirect", "上游返回了无效的登录跳转地址")
			}
			next = u.ResolveReference(redirect).String()
			continue
		}
		warmed = true
		break
	}
	if !warmed {
		return nil, Err(502, "login_redirect_limit", "上游登录跳转次数过多，已停止")
	}
	stage("正在验证账号邮箱")
	gen := p.sentinelToken
	if gen == nil {
		gen = p.generateSentinel
	}
	token, so, err := gen(ctx, "authorize_continue")
	if err != nil {
		return nil, err
	}
	p.sentinel, p.so = token, so
	continueBody := map[string]any{"username": map[string]any{"value": in.Email, "kind": "email"}}
	if in.Route == "codex" {
		continueBody["screen_hint"] = "login"
	}
	d, err := p.post(ctx, "/api/accounts/authorize/continue", continueBody)
	if err != nil {
		return nil, err
	}
	passwordSent, mfaSent := false, false
	for i := 0; i < 8; i++ {
		page := str(obj(d["page"])["type"])
		next = str(d["continue_url"])
		if err = loginNeedsInput(page, next); err != nil {
			return nil, err
		}
		state := strings.ToLower(page + " " + next)
		switch {
		case strings.Contains(state, "mfa"):
			if mfaSent {
				return nil, Err(409, "login_interactive_required", "上游仍要求二次验证，请使用浏览器授权")
			}
			if in.TOTPSecret == "" {
				return nil, Err(409, "login_totp_required", "账号需要 2FA，请补充 TOTP 长期密钥后重试")
			}
			stage("正在验证 2FA")
			code, e := loginTOTP(in.TOTPSecret, time.Now())
			if e != nil {
				return nil, e
			}
			challenge := str(obj(obj(d["page"])["payload"])["challenge_id"])
			if challenge == "" {
				u, _ := url.Parse(next)
				if u != nil {
					parts := strings.Split(strings.TrimRight(u.Path, "/"), "/")
					if len(parts) > 1 && parts[len(parts)-2] == "mfa-challenge" {
						challenge = parts[len(parts)-1]
					}
				}
			}
			if challenge == "" {
				return nil, Err(409, "login_interactive_required", "缺少二次验证会话标识，请使用浏览器授权")
			}
			d, err = p.post(ctx, "/api/accounts/mfa/verify", map[string]any{"code": code, "type": "totp", "id": challenge})
			mfaSent = true
		case strings.Contains(state, "password"):
			if passwordSent {
				return nil, Err(400, "login_password_invalid", "密码验证未通过，请检查密码或使用浏览器授权")
			}
			stage("正在验证账号密码")
			d, err = p.post(ctx, "/api/accounts/password/verify", map[string]any{"password": in.Password})
			passwordSent = true
		default:
			if next == "" {
				return nil, Err(409, "login_interactive_required", "上游未返回授权跳转，请使用浏览器授权")
			}
			stage("正在完成 Codex 授权")
			code, e := p.follow(ctx, next)
			if e != nil {
				return nil, e
			}
			p.oauth.Code = code
			stage("正在获取 AT 和 RT")
			return p.exchange(ctx, in)
		}
		if err != nil {
			return nil, err
		}
	}
	return nil, Err(502, "login_step_limit", "登录步骤过多，已停止")
}
func (p *passwordLoginClient) exchange(ctx context.Context, in passwordLoginInput) (json.RawMessage, error) {
	fields := map[string]string{"client_id": p.oauth.Provider.ClientID, "code_verifier": p.oauth.Verifier, "grant_type": "authorization_code", "code": p.oauth.Code, "redirect_uri": p.oauth.Provider.RedirectURI}
	var body io.Reader
	contentType := "application/x-www-form-urlencoded"
	if p.oauth.Route == "web" {
		body = strings.NewReader(string(compactJSON(fields)))
		contentType = "application/json"
	} else {
		form := url.Values{}
		for key, value := range fields {
			form.Set(key, value)
		}
		body = strings.NewReader(form.Encode())
	}
	u, err := p.resolve(p.oauth.Provider.TokenURL)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", u.String(), body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", p.s.a.UserAgent)
	if p.oauth.Route == "web" {
		req.Header.Set("Origin", "https://platform.openai.com")
		req.Header.Set("Referer", "https://platform.openai.com/")
		req.Header.Set("Auth0-Client", accountOAuthWebAuth0Client)
	}
	for _, cookie := range p.s.jar.Cookies(u) {
		req.AddCookie(cookie)
	}
	resp, err := p.s.do(req)
	if err != nil {
		return nil, Err(502, "login_connection_failed", "兑换凭据连接失败，请重新登录")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil || len(raw) > 1<<20 {
		return nil, Err(502, "login_invalid_response", "无法读取凭据响应")
	}
	d, err := loginResponse(raw, resp.StatusCode)
	if err != nil {
		return nil, err
	}
	if str(d["access_token"]) == "" || str(d["refresh_token"]) == "" {
		return nil, Err(502, "login_tokens_missing", "授权未返回完整 AT 和 RT，请重新授权")
	}
	claims := tokenClaims(str(d["access_token"]))
	profile := obj(claims["https://api.openai.com/profile"])
	id := tokenClaims(str(d["id_token"]))
	email := firstNonEmptyString(id["email"], claims["email"], profile["email"])
	if email != "" && !strings.EqualFold(email, in.Email) {
		return nil, Err(409, "login_identity_mismatch", "授权账号邮箱与导入账号不一致，已停止")
	}
	// AT/RT must come from this selected client, never a second OAuth route.
	if azp := str(claims["azp"]); azp != "" && azp != p.oauth.Provider.ClientID {
		return nil, Err(409, "login_client_mismatch", "上游返回的令牌客户端与授权线路不一致，未保存凭据")
	}
	d["email"] = in.Email
	d["route"] = p.oauth.Route
	d["client_id"] = p.oauth.Provider.ClientID
	d["group_id"] = in.GroupID
	auth, idAuth := obj(claims["https://api.openai.com/auth"]), obj(id["https://api.openai.com/auth"])
	d["plan"] = firstNonEmptyString(auth["chatgpt_plan_type"], idAuth["chatgpt_plan_type"], d["plan"])
	if accountID := firstNonEmptyString(auth["chatgpt_account_id"], idAuth["chatgpt_account_id"]); accountID != "" {
		d["account_id"] = accountID
	}
	d["device_id"] = p.s.a.DeviceID
	d["user_agent"] = p.s.a.UserAgent
	d["source"] = "password_login"
	d["password"] = in.Password
	if len(in.SourceRecord) > 0 {
		d["source_record"] = in.SourceRecord
	}
	if in.TOTPSecret != "" {
		d["totp_secret"] = in.TOTPSecret
	}
	d["last_token_refresh_at"] = time.Now().UTC()
	return compactJSON(d), nil
}
func (n *Native) passwordLogin(ctx context.Context, in passwordLoginInput, stage func(string)) (json.RawMessage, error) {
	if err := normalizePasswordLogin(&in); err != nil {
		return nil, err
	}
	m := newAccountOAuthManager()
	start, err := m.start(in.Email, in.Route, in.GroupID)
	if err != nil {
		return nil, err
	}
	s := n.session(Account{ID: uuid.NewString(), DeviceID: uuid.NewString()})
	defer s.close()
	origin := "https://auth.openai.com"
	u, _ := url.Parse(origin)
	s.jar.SetCookies(u, []*http.Cookie{{Name: "oai-did", Value: s.a.DeviceID, Path: "/", Secure: true}})
	p := &passwordLoginClient{s: s, oauth: m.sessions[start.SessionID], origin: origin}
	return p.run(ctx, in, start.AuthorizeURL, stage)
}
