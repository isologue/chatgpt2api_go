package core

import (
	"regexp"
	"strings"
)

// 仅识别上游工具的结构化错误，不扫描用户回显、提示词或普通助手正文。
var imageToolLimitText = regexp.MustCompile(`(?i)(?:reached|exceeded).{0,100}(?:image generation|image requests?).{0,40}(?:limit|quota)|(?:image generation|image requests?).{0,80}(?:limit|quota).{0,40}(?:reached|exceeded)|(?:已达到|已达|超过|超出).{0,50}(?:图像|图片).{0,40}(?:上限|限额|额度)|(?:图像|图片).{0,40}(?:额度|限额).{0,20}(?:用尽|耗尽)`)

func imageToolRateLimit(message map[string]any) *APIError {
	role := str(obj(message["author"])["role"])
	if role != "tool" && role != "assistant" {
		return nil
	}
	content := obj(message["content"])
	if str(content["content_type"]) != "system_error" {
		if str(content["content_type"]) != "text" || str(message["status"]) != "finished_successfully" {
			return nil
		}
		text := str(content["text"])
		if text == "" {
			for _, part := range array(content["parts"]) {
				text += str(part)
			}
		}
		if role == "assistant" {
			// 完整可见最终回复单独按明确额度断言识别，不能扫描隐藏推理。
			text = visibleText(message)
			if !assistantImageQuotaRejection(text) && !imageFreeQueueRejection(text) {
				return nil
			}
		} else if !upstreamQuotaRejection(text) && !imageFreeQueueRejection(text) {
			return nil
		}
		reason := "image_quota_or_rate_limit"
		queueBusy := imageFreeQueueRejection(text)
		if queueBusy {
			reason = "image_free_queue"
		}
		err := upstreamError(429, compactJSON(map[string]any{"error": map[string]any{"code": reason, "message": text}}))
		if queueBusy && err.RateLimited {
			err.Message = "上游免费生图通道排队中，请稍后重试"
		}
		err.rawResponse, err.rawResponseTruncated = boundedRawResponse(compactJSON(message))
		return err
	}
	codes := []string{str(content["name"]), str(content["code"]), str(content["error_code"]), str(obj(content["error"])["code"])}
	reason := firstString(content["name"], content["code"], content["error_code"], obj(content["error"])["code"])
	text := firstString(content["text"], content["message"], obj(content["error"])["message"])
	known := false
	for _, code := range codes {
		normalized := strings.NewReplacer("_", "", "-", "", " ", "").Replace(strings.ToLower(code))
		matched := strings.Contains(normalized, "ratelimit") || strings.Contains(normalized, "throttl")
		switch normalized {
		case "uploadprotectionlimitexceeded", "imagegenerationlimitexceeded", "imagequotaexhausted", "quotaexceeded", "insufficientquota":
			matched = true
		}
		if matched {
			known, reason = true, code
			break
		}
	}
	if !known && !imageToolLimitText.MatchString(text) && !upstreamQuotaRejection(text) {
		return nil
	}
	if reason == "" {
		reason = "image_tool_rate_limit"
	}
	// 复用现有恢复时间解析（含一分钟余量）和不扣分的限流结算。
	err := upstreamError(429, compactJSON(map[string]any{"error": map[string]any{"code": reason, "message": text}}))
	err.rawResponse, err.rawResponseTruncated = boundedRawResponse(compactJSON(content))
	return err
}

const imageTargetMissingMessage = "未获取到提示词要求的参考图，请再次上传参考图后重试"
const imageTargetMissingExplanationSeparator = "\n\n上游说明：\n"

// 仅匹配明确缺少图片目标的工具诊断；普通助手回复、提示词和进行中的片段不参与分类。
var imageTargetMissingText = regexp.MustCompile(`(?i)\bno\s+(?:usable|available|valid)\s+(?:image(?:\s+(?:edit|editing))?\s+target|reference\s+image|input\s+image)s?\b|\b(?:cannot|could not|unable to)\s+(?:find|locate|access)\s+(?:the\s+|a\s+|any\s+)?(?:reference|input|original)\s+image\b|(?:未找到|未获取到|无法找到|无法获取|没有)(?:任何)?(?:可用的?)?(?:图片编辑目标|图像编辑目标|参考图(?:片|像)?|原始图(?:片|像)?)`)

var assistantMissingImageRequest = regexp.MustCompile(`(?i)^(?:请(?:重新|再次)?上传[^。！？\n]{0,100}(?:原始[^。！？\n]{0,20}图(?:片)?|原图|参考图(?:片)?)|please (?:re[- ]?upload|upload again)[^.!?\n]{0,100}(?:original|reference|input) image)`)
var assistantMissingImageReason = regexp.MustCompile(`(?i)(?:目前|现在|当前)?(?:没有|尚未|未能|未)收到[^。！？\n]{0,45}(?:原图|原始[^。！？\n]{0,15}图(?:片)?|参考图(?:片)?)|目前(?:无法确认原图|无法[^。！？\n]{0,30}(?:原图|参考图))|(?:i (?:have not|haven't|haven’t) received|i (?:cannot|can't|can’t) access)[^.!?\n]{0,60}(?:original|reference|input) image`)

// 有些上游回复会说明参考图里只有原材料、缺少完整成品，并要求补传成品图，
// 而不是直接说“没有收到参考图”。这种同样是缺少可用目标，不应按账号生成失败切号扣分。
var assistantIncompleteReferenceDescription = regexp.MustCompile(`(?i)(?:仅|只)(?:展示|显示|包含|提供|呈现).{0,120}(?:没有|并非|不是|缺少|未包含|未提供).{0,50}(?:完整|成品).{0,50}(?:成品|产品|商品|参考图|图片|照片|实物)|(?:only|just)\s+(?:shows?|contains?|depicts?).{0,120}(?:does not|doesn't|not|without|missing).{0,50}(?:complete|finished).{0,50}(?:product|reference image)`)
var assistantRequestCompleteReference = regexp.MustCompile(`(?i)(?:请|建议|需要).{0,50}(?:补充上传|重新上传|再次上传|上传).{0,100}(?:完整|成品).{0,50}(?:成品|产品|商品|参考图|图片|照片|实物)|please.{0,40}(?:upload|re[- ]?upload).{0,100}(?:complete|finished).{0,50}(?:product|reference image)`)

func assistantImageTargetMissing(message map[string]any) bool {
	if str(message["status"]) != "finished_successfully" || str(obj(message["content"])["content_type"]) != "text" {
		return false
	}
	text := normalizeMissingImageText(visibleText(message))
	return assistantMissingImageRequest.MatchString(text) && assistantMissingImageReason.MatchString(text) ||
		assistantMissingNumberedImage(text) ||
		assistantIncompleteReferenceDescription.MatchString(text) && assistantRequestCompleteReference.MatchString(text)
}

func normalizeMissingImageText(text string) string {
	var visible []string
	inCode := false
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			inCode = !inCode
			continue
		}
		if inCode || strings.HasPrefix(line, ">") || strings.HasPrefix(line, "示例：") || strings.HasPrefix(strings.ToLower(line), "example:") {
			continue
		}
		visible = append(visible, line)
	}
	return strings.Join(strings.Fields(strings.NewReplacer("**", "", "__", "", "`", "").Replace(strings.Join(visible, " "))), " ")
}

func assistantMissingNumberedImage(text string) bool {
	text = normalizeMissingImageText(text)
	lower := strings.ToLower(text)
	hasUpload := strings.Contains(text, "请再上传") || strings.Contains(text, "请补传") || strings.Contains(text, "请补充上传") || strings.Contains(text, "\u8bf7\u4e0a\u4f20") || strings.Contains(text, "\u8bf7\u8865\u5145") || strings.Contains(text, "\u8bf7\u5148\u4e0a\u4f20") || strings.Contains(text, "\u8bf7\u518d\u6b21\u4e0a\u4f20") || strings.Contains(text, "\u8bf7\u91cd\u65b0\u4e0a\u4f20") || strings.Contains(lower, "please upload")
	hasMissing := strings.Contains(text, "\u5c1a\u672a\u6536\u5230") || strings.Contains(text, "\u672a\u6536\u5230") || strings.Contains(text, "\u6ca1\u6709\u6536\u5230") || strings.Contains(text, "\u7f3a\u5c11") || strings.Contains(text, "\u4ec5\u6536\u5230") || strings.Contains(text, "\u53ea\u6536\u5230") || strings.Contains(text, "\u5176\u4e2d\u6ca1\u6709")
	hasReference := strings.Contains(text, "\u53c2\u8003\u56fe") || strings.Contains(text, "\u4ea7\u54c1\u56fe") || strings.Contains(text, "\u5b9e\u7269\u56fe") || strings.Contains(text, "\u4ea7\u54c1\u5b9e\u4f53") || strings.Contains(lower, "reference image") || strings.Contains(lower, "product image") || strings.Contains(lower, "img_0")
	return hasUpload && hasMissing && hasReference
}

// 说明随现有 Message 持久化，确保异步查询、重启及幂等重放不依赖临时原始响应。
// 只附加 assistant 最终可见的文本，不向调用方透传工具诊断、隐藏推理或内部元数据。
func imageTargetMissingError(message map[string]any) *APIError {
	err := Err(400, "image_target_missing", imageTargetMissingMessage)
	if str(obj(message["content"])["content_type"]) == "text" {
		if text := strings.TrimSpace(visibleText(message)); text != "" && text != imageTargetMissingMessage {
			err.Message += imageTargetMissingExplanationSeparator + text
		}
	}
	err.rawResponse, err.rawResponseTruncated = boundedRawResponse(compactJSON(message))
	return err
}

func imageToolFailure(message map[string]any) *APIError {
	if err := imageToolRateLimit(message); err != nil {
		return err
	}
	if err := imageOperationalFailure(message); err != nil {
		return err
	}
	role := str(obj(message["author"])["role"])
	if role != "tool" && !(role == "assistant" && yes(obj(message["metadata"])["is_error"])) {
		if !assistantImageTargetMissing(message) {
			return nil
		}
		return imageTargetMissingError(message)
	}
	// 当前图片链路内按角色、完成状态和明确诊断识别。
	// author.name 可能是 t2uay3k.sj1i4kz 等动态别名，不能用名称排除实际图片工具。
	switch str(message["status"]) {
	case "finished_successfully", "finished_error", "failed", "error":
	default:
		return nil
	}
	content := obj(message["content"])
	switch str(content["content_type"]) {
	case "text", "system_error":
	default:
		return nil
	}
	var text strings.Builder
	text.WriteString(str(content["text"]))
	if text.Len() == 0 {
		text.WriteString(str(content["message"]))
	}
	for _, part := range array(content["parts"]) {
		text.WriteString(str(part))
	}
	if !imageTargetMissingText.MatchString(text.String()) && !(role == "assistant" && assistantMissingNumberedImage(text.String())) {
		return nil
	}
	return imageTargetMissingError(message)
}

// SSE 的 HTTP 200 不能代表业务成功：错误可能位于事件信封或 v/metadata。
// 只检查这些已知信封，不递归扫描消息正文、用户附件和任意 metadata 子树。
func imageStreamFailure(event map[string]any) *APIError {
	envelopes := []map[string]any{event, obj(event["v"])}
	if str(event["type"]) == "server_ste_metadata" {
		envelopes = append(envelopes, obj(event["metadata"]))
	}
	for _, envelope := range envelopes {
		if str(obj(envelope["author"])["role"]) == "user" {
			continue
		}
		detail, code := envelope["error"], str(envelope["error_code"])
		meaningful := false
		switch value := detail.(type) {
		case map[string]any:
			meaningful = len(value) > 0
		case string:
			meaningful = strings.TrimSpace(value) != ""
		case bool:
			meaningful = value
		}
		if !meaningful && code == "" {
			if str(envelope["type"]) != "error" || str(envelope["message"]) == "" {
				continue
			}
			detail = str(envelope["message"])
		}
		if detail == nil || detail == false || detail == "" {
			detail = map[string]any{"code": code, "message": str(envelope["message"])}
		}
		// 业务错误码单独放在 error_code 时也参与既有审核/限流分类。
		// 保留触发错误的 SSE envelope，避免日志只剩下“消息流中的错误”。
		// 该内容仍受 boundedRawResponse 的 64 KiB 上限约束，不会随异常事件无限增长。
		raw := compactJSON(map[string]any{
			"error":          detail,
			"error_code":     code,
			"upstream_event": streamErrorEnvelope(event, envelope),
		})
		status := 502
		for _, value := range []any{envelope["status_code"], obj(detail)["status_code"], obj(detail)["status"]} {
			if number, ok := value.(float64); ok && number >= 400 && number <= 599 {
				status = int(number)
				break
			}
		}
		switch strings.ToLower(firstString(obj(detail)["code"], code)) {
		case "invalid_token", "token_expired", "token_invalidated", "account_token_invalid":
			status = 401
		}
		err := upstreamError(status, raw)
		if !err.RateLimited && !err.Invalidate && err.Code != "content_policy_violation" && err.Code != "input_too_large" {
			// 明确业务错误不等于账号失效；仍可有限切号，但不据此扣分或停用。
			err.Code = "upstream_stream_error"
			err.Message = "上游生成流返回明确错误"
			err.Penalty = 0
			err.Cooldown = 0
		}
		return err
	}
	return nil
}

// streamErrorEnvelope 提取错误事件的诊断上下文。完整事件可能包含大段消息回显，
// 这里只保留错误相关字段，既能看到上游的 request/trace id 和 reason，也避免把无关正文写入错误日志。
func streamErrorEnvelope(event, envelope map[string]any) map[string]any {
	out := map[string]any{}
	copyStreamErrorFields(out, event)
	copyStreamErrorFields(out, envelope)
	if eventType := str(event["type"]); eventType != "" {
		out["event_type"] = eventType
	}
	for _, key := range []string{"v", "metadata"} {
		if context := streamErrorFields(obj(event[key])); len(context) > 0 {
			out[key] = context
		}
	}
	if len(out) == 0 {
		return map[string]any{"event_type": str(event["type"])}
	}
	return out
}

func copyStreamErrorFields(dst, src map[string]any) {
	for key, value := range streamErrorFields(src) {
		dst[key] = value
	}
}

func streamErrorFields(src map[string]any) map[string]any {
	out := map[string]any{}
	for _, key := range []string{
		"type", "error", "error_code", "code", "message", "detail", "reason",
		"status", "status_code", "request_id", "trace_id", "retry_after", "name",
	} {
		if value, ok := src[key]; ok && value != nil {
			out[key] = value
		}
	}
	return out
}
