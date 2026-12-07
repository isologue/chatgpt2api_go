package core

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type speechTestGenerator struct {
	call func(context.Context, Account, speechInput, map[string]float64) (speechResult, error)
}

func (g speechTestGenerator) Generate(context.Context, Account, Request, map[string]float64) ([]Artifact, error) {
	panic("unexpected image call")
}
func (g speechTestGenerator) Speech(ctx context.Context, account Account, in speechInput, stages map[string]float64) (speechResult, error) {
	return g.call(ctx, account, in, stages)
}

func TestSpeechHTTPDefaultsBinaryAndWireLog(t *testing.T) {
	c := testConfig(t)
	clip := audioTestBytes()
	store := &captureTestStore{memoryStore: newMemoryStore(), payloads: map[string]payloadRecord{}}
	var path string
	gen := speechTestGenerator{call: func(ctx context.Context, a Account, in speechInput, stages map[string]float64) (speechResult, error) {
		if in.Model != "gpt-tts" || in.Voice != "cove" || in.ResponseFormat != "mp3" || in.Input != "你好" {
			t.Errorf("wrong defaults: %+v", in)
		}
		path = filepath.Join(t.TempDir(), "speech.mp3")
		if err := os.WriteFile(path, clip, 0600); err != nil {
			t.Fatal(err)
		}
		return speechResult{Path: path, ContentType: "audio/mpeg", Size: int64(len(clip)), cleanup: func() { os.Remove(path) }}, nil
	}}
	e := NewEngine(c, NewPool(testAccounts(1), 1), store, gen)
	defer e.Close()
	raw := `{"input":"你好"}`
	w := requestJSON(t, NewHandler(e), "POST", "/v1/audio/speech", raw, c.APIKey)
	if w.Code != 200 || w.Header().Get("Content-Type") != "audio/mpeg" || !bytes.Equal(w.Body.Bytes(), clip) {
		t.Fatal(w.Code, w.Header(), w.Body.String())
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("temporary output not removed", err)
	}
	if e.textSlots.Used() != 0 {
		t.Fatal("leaked text slots")
	}
	store.captureMu.Lock()
	defer store.captureMu.Unlock()
	if len(store.payloads) != 1 {
		t.Fatal("missing wire log", len(store.payloads))
	}
	for _, record := range store.payloads {
		saved, err := os.ReadFile(filepath.Join((&API{Engine: e}).payloadDir(), record.File))
		if err != nil || string(record.Request) != raw || !bytes.Equal(saved, clip) || record.Status != 200 {
			t.Fatal("wire payload altered", record, err)
		}
	}
}

func TestSpeechHTTPValidation(t *testing.T) {
	for _, tc := range []struct{ body, code string }{
		{`{}`, "invalid_audio_request"},
		{`null`, "invalid_json"},
		{`[]`, "invalid_json"},
		{`{"input":"x"} {}`, "invalid_json"},
		{`{"input":42}`, "invalid_json"},
		{`{"input":"x","voice":"unknown"}`, "invalid_voice"},
		{`{"input":"x","response_format":"json"}`, "invalid_audio_format"},
		{`{"input":"x","speed":0.1}`, "invalid_speed"},
		{`{"input":"x","speed":1.5}`, "unsupported_parameter"},
	} {
		t.Run(tc.body, func(t *testing.T) {
			c := testConfig(t)
			e := NewEngine(c, NewPool(nil, 1), newMemoryStore(), speechTestGenerator{call: func(context.Context, Account, speechInput, map[string]float64) (speechResult, error) {
				t.Fatal("invalid request reached upstream")
				return speechResult{}, nil
			}})
			defer e.Close()
			w := requestJSON(t, NewHandler(e), "POST", "/v1/audio/speech", tc.body, c.APIKey)
			if w.Code != 400 || !strings.Contains(w.Body.String(), tc.code) {
				t.Fatal(w.Code, w.Body.String())
			}
		})
	}
}

func TestSpeechRetryRoutingAndTimeout(t *testing.T) {
	c := testConfig(t)
	accounts := testAccounts(3)
	accounts[0].Route = "codex"
	var calls int
	gen := speechTestGenerator{call: func(ctx context.Context, a Account, in speechInput, stages map[string]float64) (speechResult, error) {
		calls++
		if a.Route == "codex" {
			t.Fatal("selected Codex account")
		}
		if calls == 1 {
			return speechResult{}, RetryError("upstream_rate_limited", "limited")
		}
		path := filepath.Join(t.TempDir(), "speech.wav")
		clip := audioTestBytes()
		if err := os.WriteFile(path, clip, 0600); err != nil {
			t.Fatal(err)
		}
		return speechResult{Path: path, Size: int64(len(clip)), ContentType: "audio/wav", cleanup: func() { os.Remove(path) }}, nil
	}}
	e := NewEngine(c, NewPool(accounts, 1), newMemoryStore(), gen)
	defer e.Close()
	h := NewHandler(e)
	w := requestJSON(t, h, "POST", "/v1/audio/speech", `{"input":"hello","voice":"ALLOY","response_format":" WAV ","speed":1}`, c.APIKey)
	if w.Code != 200 || calls != 2 {
		t.Fatal(w.Code, w.Body.String(), calls)
	}
	gen.call = func(ctx context.Context, _ Account, _ speechInput, _ map[string]float64) (speechResult, error) {
		<-ctx.Done()
		return speechResult{}, ctx.Err()
	}
	e.Generator = gen
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	r := httptest.NewRequest("POST", "/v1/audio/speech", strings.NewReader(`{"input":"timeout"}`)).WithContext(ctx)
	r.Header.Set("Authorization", "Bearer "+c.APIKey)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 504 || !strings.Contains(w.Body.String(), "audio_timeout") {
		t.Fatal(w.Code, w.Body.String())
	}
	if e.textSlots.Used() != 0 {
		t.Fatal("leaked slot")
	}
}

func TestNativeSpeechProtocolProxyAndTextMismatch(t *testing.T) {
	for _, mismatch := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "rewritten"}[mismatch], func(t *testing.T) {
			base := newMockUpstream(t)
			var synthCalls atomic.Int64
			var sessionID string
			clip := audioTestBytes()
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/backend-api/conversation":
					var payload map[string]any
					if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
						t.Error(err)
						return
					}
					if r.Header.Get("OpenAI-Sentinel-Chat-Requirements-Token") == "" || r.Header.Get("Authorization") != "Bearer token-0" {
						t.Error("missing authenticated fingerprint")
					}
					sessionID = r.Header.Get("OAI-Session-Id")
					content := obj(obj(array(payload["messages"])[0])["content"])
					prompt := str(array(content["parts"])[0])
					if !strings.HasSuffix(prompt, "你好") || str(payload["model"]) != "gpt-6" {
						t.Error("wrong echo request", payload)
					}
					value := "你好"
					if mismatch {
						value = "改写后的内容"
					}
					message := textFixture("speech-message", "assistant", "final", value)
					message["status"] = "finished_successfully"
					w.Header().Set("Content-Type", "text/event-stream")
					io.WriteString(w, "data: "+string(compactJSON(map[string]any{"conversation_id": "speech-conversation", "message": message}))+"\n\ndata: [DONE]\n\n")
				case "/backend-api/synthesize":
					synthCalls.Add(1)
					if r.URL.Query().Get("conversation_id") != "speech-conversation" || r.URL.Query().Get("message_id") != "speech-message" || r.URL.Query().Get("voice") != "alloy" || r.URL.Query().Get("format") != "wav" {
						t.Error("incorrect synthesis query", r.URL)
					}
					if r.Header.Get("Authorization") != "Bearer token-0" {
						t.Error("synthesis changed identity")
					}
					if sessionID == "" || r.Header.Get("OAI-Session-Id") != sessionID {
						t.Error("synthesis changed session fingerprint")
					}
					w.Header().Set("Content-Type", "audio/wav")
					w.Write(clip)
				default:
					base.handle(w, r)
				}
			}))
			defer upstream.Close()
			var proxyCalls atomic.Int64
			proxy := testForwardProxy(t, &proxyCalls)
			c := testConfig(t)
			c.UpstreamURL = upstream.URL
			c.Proxy = proxyConfig{Mode: "proxy", Proxies: []string{proxy.URL}}
			accounts := testAccounts(1)
			n, err := NewNative(c, NewPool(accounts, 1), newMemoryStore())
			if err != nil {
				t.Fatal(err)
			}
			defer n.Close()
			stages := map[string]float64{}
			result, err := n.Speech(context.Background(), accounts[0], speechInput{Input: "你好", Voice: "alloy", ResponseFormat: "wav"}, stages)
			if mismatch {
				if err == nil || AsError(err).Code != "audio_text_mismatch" || synthCalls.Load() != 0 {
					t.Fatal("rewritten text synthesized", err, synthCalls.Load())
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				data, err := os.ReadFile(result.Path)
				result.cleanup()
				if err != nil || !bytes.Equal(data, clip) || result.ContentType != "audio/wav" || synthCalls.Load() != 1 || proxyCalls.Load() < 1 {
					t.Fatal("invalid output or proxy bypass", err, result, proxyCalls.Load())
				}
				for _, stage := range []string{"账号校验", "语音文本准备", "语音合成与下载"} {
					if _, ok := stages[stage]; !ok {
						t.Error("missing stage", stage)
					}
				}
			}
			assertAudioClean(t, c)
		})
	}
}

func TestSpeechNativeRejectsErrorBodyAndTruncatedAudio(t *testing.T) {
	for _, tc := range []struct {
		name             string
		status           int
		mime, body, code string
		truncated        bool
	}{
		{"401", 401, "application/json", `{"error":"token expired"}`, "account_token_invalid", false},
		{"429", 429, "application/json", `{"detail":"too many requests"}`, "upstream_rate_limited", false},
		{"json", 200, "application/json", `{"error":"failed"}`, "audio_synthesis_invalid_response", false},
		{"fake-audio", 200, "audio/mpeg", `{"error":"failed"}`, "audio_synthesis_invalid_response", false},
		{"html", 200, "text/html", "<html>gateway failure</html>", "audio_synthesis_invalid_response", false},
		{"empty", 200, "audio/wav", "", "audio_synthesis_empty", false},
		{"truncated", 200, "audio/wav", string(audioTestBytes()), "audio_synthesis_read_failed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.mime)
				if tc.truncated {
					w.Header().Set("Content-Length", "10000")
				}
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			defer upstream.Close()
			c := testConfig(t)
			c.UpstreamURL = upstream.URL
			n, err := NewNative(c, NewPool(nil, 1), newMemoryStore())
			if err != nil {
				t.Fatal(err)
			}
			defer n.Close()
			s := n.session(testAccounts(1)[0])
			defer s.close()
			_, err = n.synthesizeSpeech(context.Background(), s, speechInput{Voice: "alloy", ResponseFormat: "wav"}, textResult{ConversationID: "c", MessageID: "m"}, map[string]float64{})
			if err == nil || AsError(err).Code != tc.code {
				t.Fatal(err)
			}
			if !tc.truncated && string(AsError(err).rawResponse) != tc.body {
				t.Fatal("raw upstream error lost", err)
			}
			assertAudioClean(t, c)
			if n.downloadActive.Load() != 0 || n.downloadWaiting.Load() != 0 {
				t.Fatal("leaked download capacity")
			}
		})
	}
}

func TestSpeechKeyRestrictionsAndAdmission(t *testing.T) {
	for _, tc := range []struct {
		name    string
		routes  []string
		group   string
		blocked bool
		status  int
	}{
		{name: "codex-key", routes: []string{"codex"}, status: 403},
		{name: "group-key", routes: []string{"web"}, group: "wanted", status: 200},
		{name: "full", blocked: true, status: 429},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testConfig(t)
			accounts := testAccounts(3)
			accounts[0].Route = "codex"
			accounts[0].GroupID = "wanted"
			accounts[0].Score = 100
			accounts[1].Route = "web"
			accounts[1].GroupID = "other"
			accounts[1].Score = 90
			accounts[2].Route = "web"
			accounts[2].GroupID = "wanted"
			calls := 0
			gen := speechTestGenerator{call: func(_ context.Context, a Account, in speechInput, _ map[string]float64) (speechResult, error) {
				calls++
				if a.ID != accounts[2].ID {
					t.Error("account group restriction bypassed", a.ID)
				}
				path := filepath.Join(t.TempDir(), "speech.mp3")
				if err := os.WriteFile(path, []byte("ID3test"), 0600); err != nil {
					t.Fatal(err)
				}
				return speechResult{Path: path, Size: 7, ContentType: "audio/mpeg", cleanup: func() { os.Remove(path) }}, nil
			}}
			e := NewEngine(c, NewPool(accounts, 1), newMemoryStore(), gen)
			defer e.Close()
			key := managedAPIKey{ID: "test-scoped-key", Key: c.APIKey, Enabled: true, Routes: tc.routes, GroupID: tc.group}
			e.access.snapshot.Store(&accessSnapshot{keys: map[string]managedAPIKey{keyDigest(c.APIKey): key}})
			if tc.blocked {
				for i := 0; i < e.textSlots.Limit(); i++ {
					e.textSlots.TryAcquire()
				}
				defer func() {
					for i := 0; i < e.textSlots.Limit(); i++ {
						e.textSlots.Release()
					}
				}()
			}
			w := requestJSON(t, NewHandler(e), "POST", "/v1/audio/speech", `{"input":"hello"}`, c.APIKey)
			if w.Code != tc.status {
				t.Fatal(w.Code, w.Body.String())
			}
			if tc.status != 200 && calls != 0 {
				t.Fatal("rejected request reached upstream")
			}
		})
	}
}

func TestSpeechNativeSizeLimitAndDownloadWaitCancellation(t *testing.T) {
	for _, chunked := range []bool{false, true} {
		t.Run(map[bool]string{false: "known-size", true: "chunked"}[chunked], func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "audio/wav")
				if chunked {
					w.(http.Flusher).Flush()
				}
				w.Write(audioTestBytes())
			}))
			defer upstream.Close()
			c := testConfig(t)
			c.UpstreamURL = upstream.URL
			c.MaxFileBytes = 64
			n, err := NewNative(c, NewPool(nil, 1), newMemoryStore())
			if err != nil {
				t.Fatal(err)
			}
			defer n.Close()
			s := n.session(testAccounts(1)[0])
			defer s.close()
			_, err = n.synthesizeSpeech(context.Background(), s, speechInput{Voice: "alloy", ResponseFormat: "wav"}, textResult{ConversationID: "c", MessageID: "m"}, map[string]float64{})
			if err == nil || AsError(err).Code != "audio_output_too_large" {
				t.Fatal(err)
			}
			assertAudioClean(t, c)
			for i := 0; i < c.DownloadConcurrency; i++ {
				n.downloads.Acquire(context.Background())
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()
			_, err = n.synthesizeSpeech(ctx, s, speechInput{Voice: "alloy", ResponseFormat: "wav"}, textResult{ConversationID: "c", MessageID: "m"}, map[string]float64{})
			for i := 0; i < c.DownloadConcurrency; i++ {
				n.downloads.Release()
			}
			if err != context.DeadlineExceeded || n.downloadActive.Load() != 0 || n.downloadWaiting.Load() != 0 {
				t.Fatal("download wait was not cancelled", err)
			}
		})
	}
}
