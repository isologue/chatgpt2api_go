package core

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
)

func (a *API) registerAudio(m *http.ServeMux) {
	m.HandleFunc("POST /v1/audio/speech", a.auth(a.audioSpeech))
	m.HandleFunc("POST /v1/audio/transcriptions", a.auth(a.audioTranscription))
	m.HandleFunc("POST /v1/audio/translations", a.auth(func(w http.ResponseWriter, r *http.Request) {
		sendError(w, Err(501, "audio_translation_unavailable", "当前上游转写接口不支持音频翻译"))
	}))
}

type speechInput struct {
	Model          string  `json:"model"`
	Input          string  `json:"input"`
	Voice          string  `json:"voice"`
	ResponseFormat string  `json:"response_format"`
	Speed          float64 `json:"speed"`
}

type speechResult struct {
	Path, ContentType, ConversationID, MessageID string
	Size                                         int64
	cleanup                                      func()
}

type audioSpeaker interface {
	Speech(context.Context, Account, speechInput, map[string]float64) (speechResult, error)
}

var speechVoices = map[string]bool{
	"juniper": true, "maple": true, "cove": true, "breeze": true, "orbit": true,
	"glimmer": true, "ember": true, "fathom": true, "vale": true,
	"alloy": true, "ash": true, "coral": true, "echo": true, "fable": true,
	"onyx": true, "nova": true, "sage": true, "shimmer": true,
}

func (a *API) audioSpeech(w http.ResponseWriter, r *http.Request) {
	_, raw, err := readObject(w, r, 1<<20)
	if err != nil {
		sendError(w, AsError(err))
		return
	}
	a.captureWire(w, r, &wireCapture{kind: "create", request: raw, contentType: r.Header.Get("Content-Type")}, func(w http.ResponseWriter, r *http.Request) {
		a.serveSpeech(w, r, raw)
	})
}

func (a *API) serveSpeech(w http.ResponseWriter, r *http.Request, raw []byte) {
	var body speechInput
	if json.Unmarshal(raw, &body) != nil {
		sendError(w, Err(400, "invalid_json", "TTS 请求需要 JSON 对象"))
		return
	}
	body.Model = strings.TrimSpace(body.Model)
	if body.Model == "" {
		body.Model = "gpt-tts"
	}
	body.Voice = strings.ToLower(strings.TrimSpace(body.Voice))
	if body.Voice == "" {
		body.Voice = "cove"
	}
	body.ResponseFormat = strings.ToLower(strings.TrimSpace(body.ResponseFormat))
	if body.ResponseFormat == "" {
		body.ResponseFormat = "mp3"
	}
	req := Request{requestKind: "audio", Model: body.Model, Prompt: body.Input, Format: body.ResponseFormat}
	if capture, ok := r.Context().Value(wireCaptureKey{}).(*wireCapture); ok {
		capture.req = &req
	}
	if strings.TrimSpace(body.Input) == "" {
		sendError(w, Err(400, "invalid_audio_request", "TTS 请求需要非空的 input 文本"))
		return
	}
	if !speechVoices[body.Voice] {
		sendError(w, Err(400, "invalid_voice", "不支持的语音音色"))
		return
	}
	switch body.ResponseFormat {
	case "mp3", "opus", "aac", "flac", "wav", "pcm":
	default:
		sendError(w, Err(400, "invalid_audio_format", "response_format 仅支持 mp3、opus、aac、flac、wav 或 pcm"))
		return
	}
	if body.Speed != 0 && (body.Speed < 0.25 || body.Speed > 4) {
		sendError(w, Err(400, "invalid_speed", "speed 必须在 0.25 到 4 之间"))
		return
	}
	if body.Speed != 0 && body.Speed != 1 {
		sendError(w, Err(400, "unsupported_parameter", "当前 Web 语音合成仅支持 speed=1"))
		return
	}
	g, ok := a.Engine.Generator.(audioSpeaker)
	if !ok {
		sendError(w, Err(503, "audio_upstream_unavailable", "当前生成器不支持语音合成"))
		return
	}
	identity, _ := r.Context().Value(apiIdentityKey{}).(managedAPIKey)
	if len(identity.Routes) > 0 {
		allowed := false
		for _, route := range identity.Routes {
			allowed = allowed || route == "web"
		}
		if !allowed {
			sendError(w, Err(403, "audio_route_not_allowed", "语音合成需要允许 Web 线路的调用密钥"))
			return
		}
	}
	req.apiKeyID, req.apiKeyName, req.keyConcurrency = identity.ID, identity.Name, identity.Concurrency
	var audio speechResult
	var file *os.File
	_, ae := a.Engine.runTextOperation(r.Context(), req, AccountSelector{Routes: []string{"web"}, GroupID: identity.GroupID}, func(ctx context.Context, account Account, stages map[string]float64, _ func(string) error) (textResult, error) {
		var err error
		audio, err = g.Speech(ctx, account, body, stages)
		if err == nil {
			file, err = os.Open(audio.Path)
			if err != nil {
				err = Err(507, "audio_output_read_failed", "无法读取合成音频")
			}
		}
		if err != nil && audio.cleanup != nil {
			audio.cleanup()
			audio.cleanup = nil
		}
		return textResult{ConversationID: audio.ConversationID, MessageID: audio.MessageID}, err
	}, nil)
	if audio.cleanup != nil {
		defer audio.cleanup()
	}
	if ae != nil {
		sendError(w, ae)
		return
	}
	defer file.Close()
	w.Header().Set("Content-Type", audio.ContentType)
	w.Header().Set("Content-Length", strconv.FormatInt(audio.Size, 10))
	_, _ = io.Copy(w, file)
}
