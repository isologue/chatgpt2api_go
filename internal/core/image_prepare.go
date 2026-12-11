package core

import (
	"context"
	"strings"
	"time"
)

// 图片 prepare 必须使用与后续 conversation 请求一致的完整会话上下文。
// 仅提交附件 ID 会导致多图编辑被上游判为 Invalid conversation body。
func (s *session) prepareImage(ctx context.Context, payload map[string]any, headers map[string]string) (string, error) {
	started := time.Now()
	diagnostic := &PrepareDiagnostics{StartedAt: started, Outcome: "request_failed"}
	if d, ok := ctx.Value(imageDiagnosticsKey{}).(*ImageDiagnostics); ok {
		d.Prepare = diagnostic
	}
	defer func() { diagnostic.DurationMS = float64(time.Since(started).Microseconds()) / 1000 }()
	response, raw, status, err := s.jsonWithStatus(ctx, "POST", "/backend-api/f/conversation/prepare", payload, headers)
	diagnostic.HTTPStatus = status
	if err != nil {
		diagnostic.ErrorCode = AsError(err).Code
		return "", err
	}
	if err := imageStreamFailure(response); err != nil {
		diagnostic.Outcome = "upstream_error"
		diagnostic.ErrorCode = err.Code
		return "", err
	}
	diagnostic.Status = diagnosticLabel(str(response["status"]))
	token, hasField := response["conduit_token"]
	conduit, isString := token.(string)
	conduit = strings.TrimSpace(conduit)
	if conduit != "" && (diagnostic.Status == "" || diagnostic.Status == "ok") {
		diagnostic.HasConduitToken = true
		diagnostic.Outcome = "token_ready"
		return conduit, nil
	}
	// 已观察到 HTTP 200 + status=ok + 显式空令牌；此时继续提交且不携带令牌头。
	// 缺字段、畸形类型、失败状态均不能冒充该兼容分支。
	if status == 200 && diagnostic.Status == "ok" && hasField && (token == nil || isString && conduit == "") {
		diagnostic.Outcome = "token_optional"
		return "", nil
	}
	diagnostic.Outcome = "invalid_response"
	diagnostic.ErrorCode = "image_prepare_failed"
	failure := &APIError{Status: 502, Code: "image_prepare_failed", Message: "上游会话准备响应无效，未提交生成请求", Retry: true}
	failure.rawResponse, failure.rawResponseTruncated = boundedRawResponse(raw)
	return "", failure
}
