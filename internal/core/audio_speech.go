package core

import (
	"bytes"
	"context"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// 网页朗读接口只能朗读已有的助手消息，先在同一会话中准备原文。
func (n *Native) Speech(ctx context.Context, account Account, input speechInput, stages map[string]float64) (speechResult, error) {
	started := time.Now()
	account, err := n.checkAccount(ctx, account, false)
	n.measure(stages, "账号校验", started)
	if err != nil {
		return speechResult{}, err
	}
	s := n.session(account)
	defer s.close()
	model := n.config(ctx).UpstreamModel
	if model == "" {
		model = "auto"
	}
	prompt := "请原样输出下面这段文字，一个字都不要改写、增删或解释，不要添加引号或 Markdown 格式，直接输出正文：\n\n" + input.Input
	started = time.Now()
	text, err := n.textWithSession(ctx, s, textInput{Model: model, Messages: []textMessage{{Role: "user", Content: prompt}}}, stages, nil)
	n.measure(stages, "语音文本准备", started)
	if err != nil {
		return speechResult{}, err
	}
	if text.ConversationID == "" || text.MessageID == "" {
		return speechResult{}, RetryError("audio_message_missing", "上游未返回可用于朗读的会话或消息标识")
	}
	// 避免把模型改写、拒绝或解释的文本冒充调用方原文进行合成。
	normalize := func(s string) string { return strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n")) }
	if normalize(text.Text) != normalize(input.Input) {
		ae := RetryError("audio_text_mismatch", "上游改写了待朗读文本，未进行语音合成")
		ae.rawResponse, ae.rawResponseTruncated = boundedRawResponse(compactJSON(map[string]any{"conversation_id": text.ConversationID, "message_id": text.MessageID, "text": text.Text}))
		return speechResult{}, ae
	}
	return n.synthesizeSpeech(ctx, s, input, text, stages)
}

func (n *Native) synthesizeSpeech(ctx context.Context, s *session, input speechInput, text textResult, stages map[string]float64) (result speechResult, resultErr error) {
	started := time.Now()
	defer func() { n.measure(stages, "语音合成与下载", started) }()
	// 音频下载复用系统下载名额，避免高并发时无限打开响应流。
	n.downloadWaiting.Add(1)
	err := n.downloads.Acquire(ctx)
	n.downloadWaiting.Add(-1)
	if err != nil {
		return result, err
	}
	n.downloadActive.Add(1)
	defer func() { n.downloadActive.Add(-1); n.downloads.Release() }()
	query := url.Values{"conversation_id": {text.ConversationID}, "message_id": {text.MessageID}, "voice": {input.Voice}, "format": {input.ResponseFormat}}
	resp, err := s.request(ctx, "GET", "/backend-api/synthesize?"+query.Encode(), nil, map[string]string{"Accept": "audio/*, application/octet-stream"})
	if err != nil {
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		if ae, ok := err.(*APIError); ok {
			return result, ae
		}
		return result, RetryError("audio_synthesis_failed", "上游语音合成连接失败")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return result, upstreamError(resp.StatusCode, raw, resp.Header)
	}
	prefix := make([]byte, 512)
	count, err := io.ReadFull(resp.Body, prefix)
	prefix = prefix[:count]
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return result, RetryError("audio_synthesis_read_failed", "读取上游合成音频失败")
	}
	fail := func(code, message string) error {
		ae := RetryError(code, message)
		ae.rawResponse, ae.rawResponseTruncated = boundedRawResponse(prefix)
		if len(prefix) == 512 {
			ae.rawResponseTruncated = true
		}
		return ae
	}
	if len(prefix) == 0 {
		return result, fail("audio_synthesis_empty", "上游未返回合成音频")
	}
	media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	media = strings.ToLower(media)
	detected := http.DetectContentType(prefix)
	trimmed := bytes.TrimSpace(prefix)
	if strings.HasPrefix(detected, "text/") || media == "application/json" || bytes.HasPrefix(trimmed, []byte("{")) || bytes.HasPrefix(trimmed, []byte("[")) {
		return result, fail("audio_synthesis_invalid_response", "上游返回了文本或错误内容，未返回有效音频")
	}
	if media == "" || media == "application/octet-stream" {
		if strings.HasPrefix(detected, "audio/") || detected == "application/ogg" {
			media = detected
		} else {
			media = speechContentType(input.ResponseFormat)
		}
	}
	if !strings.HasPrefix(media, "audio/") && media != "application/ogg" {
		return result, fail("audio_synthesis_invalid_response", "上游返回的内容类型不是音频")
	}
	limit := n.config(ctx).fileMax()
	if resp.ContentLength > limit {
		return result, Err(502, "audio_output_too_large", "合成音频超过配置的文件大小上限")
	}
	parent := filepath.Join(n.c.ImageDir, ".audio-inputs")
	if err = os.MkdirAll(parent, 0700); err != nil {
		return result, Err(507, "audio_output_storage_failed", "无法保存合成音频")
	}
	dir, err := os.MkdirTemp(parent, "audio-speech-")
	if err != nil {
		return result, Err(507, "audio_output_storage_failed", "无法保存合成音频")
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	defer func() {
		if resultErr != nil {
			cleanup()
		}
	}()
	path := filepath.Join(dir, "speech."+input.ResponseFormat)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return result, Err(507, "audio_output_storage_failed", "无法保存合成音频")
	}
	defer file.Close()
	size, err := io.Copy(file, io.LimitReader(editContextReader{ctx: ctx, source: io.MultiReader(bytes.NewReader(prefix), resp.Body)}, limit+1))
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	if err != nil || (resp.ContentLength >= 0 && size != resp.ContentLength) {
		return result, RetryError("audio_synthesis_read_failed", "合成音频读取中断或内容不完整")
	}
	if size > limit {
		return result, Err(502, "audio_output_too_large", "合成音频超过配置的文件大小上限")
	}
	if err = file.Close(); err != nil {
		return result, Err(507, "audio_output_storage_failed", "无法保存合成音频")
	}
	n.downloadBytes.Add(size)
	return speechResult{Path: path, ContentType: media, Size: size, ConversationID: text.ConversationID, MessageID: text.MessageID, cleanup: cleanup}, nil
}

func speechContentType(format string) string {
	switch format {
	case "opus":
		return "audio/ogg"
	case "aac":
		return "audio/aac"
	case "flac":
		return "audio/flac"
	case "wav":
		return "audio/wav"
	case "pcm":
		return "audio/pcm"
	default:
		return "audio/mpeg"
	}
}
