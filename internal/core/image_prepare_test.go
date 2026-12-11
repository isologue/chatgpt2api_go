package core

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestImagePrepareOptionalTokenAndStrictFailure(t *testing.T) {
	for _, tc := range []struct {
		raw, outcome, code string
		starts             bool
	}{
		{`{"status":"ok","conduit_token":null}`, "token_optional", "", true},
		{`{"status":"ok","conduit_token":""}`, "token_optional", "", true},
		{`{"status":"ok","conduit_token":"conduit"}`, "token_ready", "", true},
		{`{"status":"ok"}`, "invalid_response", "image_prepare_failed", false},
		{`{"status":"error","conduit_token":null}`, "invalid_response", "image_prepare_failed", false},
		{`{"status":"ok","conduit_token":123}`, "invalid_response", "image_prepare_failed", false},
		{`{"error":{"code":"rate_limit_exceeded"}}`, "upstream_error", "upstream_rate_limited", false},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			c := testConfig(t)
			c.SwitchRetries = 0
			var starts atomic.Int64
			m := recoveryUpstream(t, func(_ *mockUpstream, w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path == "/backend-api/f/conversation/prepare" {
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					if str(obj(body["partial_query"])["id"]) == "" {
						t.Errorf("prepare is missing partial_query: %#v", body)
					}
					content := obj(obj(body["partial_query"])["content"])
					contentType := str(content["content_type"])
					if contentType != "text" && contentType != "multimodal_text" {
						t.Errorf("prepare is missing valid user content: %#v", content)
					}
					metadata := obj(obj(body["partial_query"])["metadata"])
					if len(array(metadata["attachments"])) != 0 {
						t.Errorf("unexpected test attachments: %#v", metadata["attachments"])
					}
					w.Header().Set("Content-Type", "application/json")
					w.Write([]byte(tc.raw))
					return true
				}
				if r.URL.Path == "/backend-api/f/conversation" {
					starts.Add(1)
					_, exists := r.Header["X-Conduit-Token"]
					if tc.outcome == "token_optional" && (exists || r.Header.Get("X-Conduit-Token") != "") {
						t.Error("empty conduit header sent")
					}
					if tc.outcome == "token_ready" && r.Header.Get("X-Conduit-Token") != "conduit" {
						t.Error("token lost")
					}
					if r.Header.Get("X-Oai-Turn-Trace-Id") == "" {
						t.Error("missing trace")
					}
				}
				return false
			})
			e, n, store := recoveryEngine(t, m, c, testAccounts(1))
			_, done, err := e.Submit(context.Background(), Request{Prompt: "fixture", N: 1})
			if err != nil {
				t.Fatal(err)
			}
			result := awaitRecoveryResult(t, done)
			attempts := <-store.attempts
			if tc.code == "" {
				if result.err != nil || result.result == nil || len(result.result.Images) != 1 {
					t.Fatal(result.err)
				}
			} else if result.err == nil || AsError(result.err).Code != tc.code {
				t.Fatal(result.err)
			}
			if len(attempts) != 1 || (starts.Load() == 1) != tc.starts {
				t.Fatal("unwanted switch/submit", starts.Load(), len(attempts))
			}
			if attempts[0].Diagnostics == nil || attempts[0].Diagnostics.Prepare == nil || attempts[0].Diagnostics.Prepare.Outcome != tc.outcome {
				t.Fatalf("missing prepare diagnostics: %+v", attempts)
			}
			a, _ := e.Pool.Get("a-0")
			wantScore := 50
			if tc.code == "" {
				wantScore++
			}
			if a.Score != wantScore || !a.Enabled {
				t.Fatal("prepare incorrectly penalized account")
			}
			assertRecoverySlotsReleased(t, e, n)
		})
	}
}

func TestImagePrepareForwardsCompleteMultiImageConversation(t *testing.T) {
	server := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/backend-api/f/conversation/prepare" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		query := obj(body["partial_query"])
		content := obj(query["content"])
		parts := array(content["parts"])
		attachments := array(obj(query["metadata"])["attachments"])
		if len(parts) != 4 || len(attachments) != 3 {
			t.Errorf("prepare lost multi-image content: parts=%d attachments=%d", len(parts), len(attachments))
		}
		for _, id := range []string{"file-a", "file-b", "file-c"} {
			found := false
			for _, part := range parts {
				if strings.Contains(str(obj(part)["asset_pointer"]), id) {
					found = true
				}
			}
			if !found {
				t.Errorf("prepare omitted attachment pointer %s", id)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","conduit_token":"fixture"}`))
	})
	testServer := httptest.NewServer(server)
	defer testServer.Close()
	c := testConfig(t)
	c.UpstreamURL = testServer.URL
	n, err := NewNative(c, NewPool(testAccounts(1), 1), newMemoryStore())
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	s := n.session(testAccounts(1)[0])
	defer s.close()
	payload := map[string]any{"action": "next", "model": "gpt-6", "partial_query": map[string]any{
		"id": "message-id",
		"content": map[string]any{"content_type": "multimodal_text", "parts": []any{
			map[string]any{"content_type": "image_asset_pointer", "asset_pointer": "file-service://file-a"},
			map[string]any{"content_type": "image_asset_pointer", "asset_pointer": "file-service://file-b"},
			map[string]any{"content_type": "image_asset_pointer", "asset_pointer": "file-service://file-c"},
			"edit these references",
		}},
		"metadata": map[string]any{"attachments": []any{
			map[string]any{"id": "file-a", "mimeType": "image/png"},
			map[string]any{"id": "file-b", "mimeType": "image/webp"},
			map[string]any{"id": "file-c", "mimeType": "image/png"},
		}},
	}}
	token, err := s.prepareImage(context.Background(), payload, map[string]string{})
	if err != nil || token != "fixture" {
		t.Fatalf("prepare failed: token=%q err=%v", token, err)
	}
}
