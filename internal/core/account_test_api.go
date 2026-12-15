package core

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"
)

// 指定账号只来自经过管理员鉴权的路径，不能由公开接口、Header 或 JSON 注入。
type accountTestKey struct{}

type accountTestCapability struct {
	ID        string   `json:"id"`
	Label     string   `json:"label"`
	Models    []string `json:"models"`
	Enabled   bool     `json:"enabled"`
	Reason    string   `json:"reason,omitempty"`
	TimeoutMS int64    `json:"timeout_ms"`
}

func (a *API) accountTestCapabilities(account Account) []accountTestCapability {
	c := a.Engine.CurrentConfig()
	_, textOK := a.Engine.Generator.(textGenerator)
	_, speechOK := a.Engine.Generator.(audioSpeaker)
	_, sttOK := a.Engine.Generator.(audioTranscriber)
	items := []accountTestCapability{
		{ID: "image", Label: "文生图", Enabled: a.Engine.Generator != nil, TimeoutMS: c.TotalTimeout.Milliseconds()},
		{ID: "edit", Label: "参考图编辑", Enabled: a.Engine.Generator != nil, TimeoutMS: c.TotalTimeout.Milliseconds()},
		{ID: "chat", Label: "文本对话", Enabled: textOK, TimeoutMS: c.textBudget().Milliseconds()},
		{ID: "search", Label: "网页搜索", Enabled: textOK, TimeoutMS: c.textBudget().Milliseconds()},
		{ID: "speech", Label: "文字转语音", Enabled: speechOK, Models: []string{"gpt-tts"}, TimeoutMS: c.textBudget().Milliseconds()},
		{ID: "transcription", Label: "语音转文字", Enabled: sttOK, Models: []string{"gpt-transcribe"}, TimeoutMS: c.textBudget().Milliseconds()},
	}
	for i := range items {
		item := &items[i]
		if !item.Enabled {
			item.Reason = "当前生成器未接通此能力"
		}
		capability := item.ID
		if capability == "edit" {
			capability = "image"
		}
		if item.Models == nil {
			item.Models = []string{}
			for _, model := range a.Engine.models.state.Load().Mappings {
				for _, kind := range model.Capabilities {
					if model.Effective && kind == capability {
						item.Models = append(item.Models, model.PublicID)
						break
					}
				}
			}
			if len(item.Models) == 0 {
				item.Enabled, item.Reason = false, "没有启用支持此能力的公开模型，请先配置模型映射"
			}
		}
		if normalizeAccountRoute(account.Route) == "codex" && capability != "image" {
			item.Enabled, item.Reason = false, "当前 Codex 线路仅接通生图；此能力需要 Web 线路账号"
		}
	}
	return items
}

func (a *API) accountTestOptions(w http.ResponseWriter, r *http.Request) {
	account, ok := a.Engine.Pool.Get(r.PathValue("id"))
	if !ok {
		sendError(w, Err(404, "account_not_found", "账号不存在或已删除"))
		return
	}
	route := normalizeAccountRoute(account.Route)
	if route == "" {
		route = "web"
	}
	// 只返回 UI 所需的非敏感标签，不发送 AT、RT、密码或扩展凭据。
	sendJSON(w, 200, map[string]any{
		"account":      map[string]any{"id": account.ID, "email": account.Email, "route": route, "plan": accountPlan(account), "group_name": account.GroupName, "enabled": account.Enabled},
		"capabilities": a.accountTestCapabilities(account),
	})
}

func (a *API) testAccountCapability(w http.ResponseWriter, r *http.Request) {
	account, ok := a.Engine.Pool.Get(r.PathValue("id"))
	if !ok {
		sendError(w, Err(404, "account_not_found", "账号不存在或已删除"))
		return
	}
	kind := r.PathValue("capability")
	var selected *accountTestCapability
	for _, capability := range a.accountTestCapabilities(account) {
		if capability.ID == kind {
			selected = &capability
			break
		}
	}
	if selected == nil {
		sendError(w, Err(404, "unknown_test_capability", "不支持的账号测试能力"))
		return
	}
	if !selected.Enabled {
		sendError(w, Err(400, "account_test_unavailable", selected.Reason))
		return
	}
	c := a.Engine.CurrentConfig()
	limit := c.generationBodyLimit()
	if kind == "edit" {
		limit = int64(c.editMaxMiB()) << 20
	}
	body, raw, err := readObject(w, r, limit)
	if err != nil {
		sendError(w, AsError(err))
		return
	}
	// 测试限定一次同步调用，不能留下关闭窗口后仍在运行的后台任务或重放旧幂等结果。
	for _, key := range []string{"async", "stream"} {
		if value, exists := body[key]; exists && !bytes.Equal(bytes.TrimSpace(value), []byte("false")) {
			sendError(w, Err(400, "invalid_account_test", "账号测试仅支持同步非流式调用，async 和 stream 必须为 false 或省略"))
			return
		}
	}
	if kind == "image" || kind == "edit" {
		if value, exists := body["n"]; exists {
			var n int
			if json.Unmarshal(value, &n) != nil || n != 1 {
				sendError(w, Err(400, "invalid_account_test", "账号测试每次仅生成 1 张图片"))
				return
			}
		}
	}
	selector := AccountSelector{AccountID: account.ID}
	if kind == "speech" || kind == "transcription" {
		selector.Routes = []string{"web"}
	}
	if ae := a.Engine.Pool.specificAccountError(selector, kind == "image" || kind == "edit"); ae != nil {
		sendError(w, ae)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(selected.TimeoutMS)*time.Millisecond)
	defer cancel()
	ctx = context.WithValue(ctx, accountTestKey{}, account.ID)
	ctx = context.WithValue(ctx, apiIdentityKey{}, managedAPIKey{ID: "admin-account-test", Name: "账号能力测试"})
	r = r.Clone(ctx)
	r.Header = r.Header.Clone()
	r.Header.Del("Idempotency-Key")
	r.Header.Set("Content-Type", "application/json")
	r.Body = io.NopCloser(bytes.NewReader(raw))
	// 使用现有解析、代理、执行器、结果输出及原始报文日志，不另写一套上游客户端。
	switch kind {
	case "image":
		r.URL.Path = "/v1/images/generations"
		a.captureCreate(w, r)
	case "edit":
		r.URL.Path = "/v1/images/edits"
		a.edit(w, r)
	case "chat", "search":
		r.URL.Path = "/v1/chat/completions"
		if kind == "search" {
			r.URL.Path = "/v1/search"
		}
		a.textRequest(w, r, kind)
	case "speech":
		r.URL.Path = "/v1/audio/speech"
		a.audioSpeech(w, r)
	case "transcription":
		r.URL.Path = "/v1/audio/transcriptions"
		a.audioTranscription(w, r)
	}
}
