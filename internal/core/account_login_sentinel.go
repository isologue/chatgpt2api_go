package core

import (
	"bytes"
	"context"
	"encoding/json"
	http "github.com/bogdanfinn/fhttp"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const loginSentinelVersion = "20260219f9f6"

func loginSentinelRunner() (string, error) {
	if path := os.Getenv("CORE_LOGIN_SENTINEL_RUNNER"); path != "" {
		if _, err := os.Stat(path); err == nil {
			return path, nil
		}
		return "", Err(503, "login_runtime_unavailable", "登录 SDK 执行器路径无效")
	}
	for _, p := range []string{"/usr/local/share/c2go-login-sentinel/runner.cjs", "third_party/login-sentinel/runner.cjs", "../../third_party/login-sentinel/runner.cjs"} {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return "", Err(503, "login_runtime_unavailable", "未找到登录 SDK 执行器，请使用包含此功能的新镜像")
}
func checkLoginRuntime() error {
	if _, err := exec.LookPath("node"); err != nil {
		return Err(503, "login_runtime_unavailable", "自动登录需要 Node.js，请使用包含此功能的新镜像")
	}
	_, err := loginSentinelRunner()
	return err
}

// Bounded output prevents a faulty SDK or helper from filling server memory.
type loginOutput struct {
	bytes.Buffer
	exceeded bool
}

func (w *loginOutput) Write(b []byte) (int, error) {
	n := len(b)
	left := (1 << 20) - w.Len()
	if left < len(b) {
		w.exceeded = true
		b = b[:max(0, left)]
	}
	w.Buffer.Write(b)
	return n, nil
}
func runLoginSDK(ctx context.Context, path string, payload map[string]any) (map[string]any, error) {
	helper, err := loginSentinelRunner()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", helper)
	cmd.Stdin = bytes.NewReader(compactJSON(payload))
	// Do not inherit application keys or database passwords in the SDK process.
	for _, k := range []string{"PATH", "SystemRoot", "WINDIR", "TEMP", "TMP", "TMPDIR"} {
		if v := os.Getenv(k); v != "" {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	cmd.Env = append(cmd.Env, "OPENAI_SENTINEL_SDK_FILE="+path)
	var stdout, stderr loginOutput
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err = cmd.Run(); err != nil {
		return nil, Err(502, "login_sentinel_failed", "执行上游登录 SDK 失败，请重试或使用浏览器授权")
	}
	var out map[string]any
	if stdout.exceeded || json.Unmarshal(stdout.Bytes(), &out) != nil || out == nil {
		return nil, Err(502, "login_sentinel_failed", "登录 SDK 返回了无效结果")
	}
	return out, nil
}
func (p *passwordLoginClient) sentinelRequest(ctx context.Context, method, target string, body []byte) ([]byte, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", p.s.a.UserAgent)
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Origin", "https://sentinel.openai.com")
	req.Header.Set("Referer", "https://sentinel.openai.com/backend-api/sentinel/frame.html?sv="+loginSentinelVersion)
	if body != nil {
		req.Header.Set("Content-Type", "text/plain;charset=UTF-8")
	}
	resp, err := p.s.do(req)
	if err != nil {
		return nil, Err(502, "login_sentinel_failed", "连接上游登录 SDK 服务失败，请检查代理")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (8<<20)+1))
	if err != nil || resp.StatusCode != 200 || len(raw) > 8<<20 || len(raw) == 0 {
		return nil, Err(502, "login_sentinel_failed", "上游登录 SDK 服务响应异常")
	}
	return raw, nil
}
func (p *passwordLoginClient) generateSentinel(ctx context.Context, flow string) (string, string, error) {
	if err := checkLoginRuntime(); err != nil {
		return "", "", err
	}
	if len(p.sdk) == 0 {
		sdk, err := p.sentinelRequest(ctx, "GET", "https://sentinel.openai.com/sentinel/"+loginSentinelVersion+"/sdk.js", nil)
		if err != nil {
			return "", "", err
		}
		p.sdk = sdk
	}
	dir, err := os.MkdirTemp("", "c2go-login-sdk-*")
	if err != nil {
		return "", "", Err(503, "login_storage_failed", "无法建立登录 SDK 临时目录")
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "sdk.js")
	if err = os.WriteFile(path, p.sdk, 0600); err != nil {
		return "", "", Err(503, "login_storage_failed", "无法保存登录 SDK 临时文件")
	}
	payload := map[string]any{"action": "requirements", "device_id": p.s.a.DeviceID, "user_agent": p.s.a.UserAgent, "platform": "Win32", "vendor": "Google Inc.", "language": "en-US", "languages": []string{"en-US", "en"}, "screen_width": "1920", "screen_height": "1080", "hardware_concurrency": 8, "timezone": "UTC", "flow": flow}
	out, err := runLoginSDK(ctx, path, payload)
	if err != nil {
		return "", "", err
	}
	proof := str(out["request_p"])
	if proof == "" {
		return "", "", Err(502, "login_sentinel_failed", "上游登录 SDK 未返回请求凭据")
	}
	raw, err := p.sentinelRequest(ctx, "POST", "https://sentinel.openai.com/backend-api/sentinel/req", compactJSON(map[string]any{"p": proof, "id": p.s.a.DeviceID, "flow": flow}))
	if err != nil {
		return "", "", err
	}
	var challenge map[string]any
	if json.Unmarshal(raw, &challenge) != nil || str(challenge["token"]) == "" {
		return "", "", Err(502, "login_sentinel_failed", "上游未返回登录验证凭据")
	}
	payload["action"] = "solve"
	payload["request_p"] = proof
	payload["challenge"] = challenge
	payload["behavior_duration_ms"] = 4200
	out, err = runLoginSDK(ctx, path, payload)
	if err != nil {
		return "", "", err
	}
	token, so := strings.TrimSpace(str(out["token"])), strings.TrimSpace(str(out["so_token"]))
	if token == "" && !yes(obj(challenge["so"])["required"]) && str(out["final_p"]) != "" {
		token = string(compactJSON(map[string]any{"p": out["final_p"], "t": out["t"], "c": challenge["token"], "id": p.s.a.DeviceID, "flow": flow}))
	}
	if token == "" || yes(obj(challenge["so"])["required"]) && so == "" {
		return "", "", Err(409, "login_verification_required", "未能完成上游登录验证，请使用浏览器授权")
	}
	return token, so, nil
}
