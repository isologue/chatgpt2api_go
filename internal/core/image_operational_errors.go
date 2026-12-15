package core

import (
	"regexp"
	"strings"
)

const upstreamImageErrorCode = "upstream_image_error"

// 只接受完整的工具诊断或可见最终回复，不扫描用户提示词、引用、代码示例或隐藏推理。
var imageFreeQueueText = regexp.MustCompile("(?i)^(?:免费排队稍后生成这张(?:图像|图片)[，, ]*或升级(?:订阅)?立即生成[。.!]?|(?:queue|wait).{0,80}for free.{0,80}upgrade.{0,80}(?:immediately|now)[.!]?)$")
var imageToolTechnicalText = regexp.MustCompile("(?i)^(?:we experienced an error when generating images[.!]?|encountered exception: <class '(?:[a-z0-9_]+[.])*(?:RuntimeError|RPCError|InternalServerError|ServiceUnavailableError|TimeoutError)'>[.]?)")
var assistantImageTechnicalText = regexp.MustCompile("(?i)^(?:抱歉|很抱歉|非常抱歉|对不起|sorry|i(?:'|’)m sorry|unfortunately)[，,:：.! ]*.{0,35}(?:图片|图像|image).{0,35}(?:生成|generation|generating).{0,60}(?:技术错误|系统错误|服务错误|运行错误|发生(?:了)?错误|出现(?:了)?错误|发生故障|出现故障|technical error|system error|service error|temporar(?:y|ily).{0,20}(?:error|unavailable))")

func imageFreeQueueRejection(text string) bool {
	return imageFreeQueueText.MatchString(normalizeMissingImageText(text))
}

func imageOperationalFailure(message map[string]any) *APIError {
	role := str(obj(message["author"])["role"])
	if role != "tool" && role != "assistant" {
		return nil
	}
	switch str(message["status"]) {
	case "finished_successfully", "finished_error", "failed", "error":
	default:
		return nil
	}
	if messagePolicyRejection(message) {
		return nil
	}
	content := obj(message["content"])
	text := firstString(content["text"], content["message"])
	if text == "" {
		for _, part := range array(content["parts"]) {
			text += str(part)
		}
	}
	if role == "assistant" {
		if str(message["status"]) != "finished_successfully" || str(content["content_type"]) != "text" || assistantImageTargetMissing(message) {
			return nil
		}
		text = normalizeMissingImageText(visibleText(message))
		if !assistantImageTechnicalText.MatchString(text) {
			return nil
		}
	} else {
		switch str(content["content_type"]) {
		case "system_error":
			known := false
			for _, name := range []string{str(content["name"]), str(content["code"]), str(content["error_code"])} {
				switch name {
				case "RuntimeError", "RPCError", "InternalServerError", "ServiceUnavailableError", "TimeoutError":
					known = true
				}
			}
			if !known && !imageToolTechnicalText.MatchString(strings.TrimSpace(text)) {
				return nil
			}
		case "text":
			if !imageToolTechnicalText.MatchString(normalizeMissingImageText(text)) {
				return nil
			}
		default:
			return nil
		}
	}
	err := &APIError{Status: 502, Code: upstreamImageErrorCode, Message: "上游图片生成服务发生错误，请稍后重试", Retry: true}
	err.rawResponse, err.rawResponseTruncated = boundedRawResponse(compactJSON(message))
	return err
}
