package core

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const imageFreeQueueFixture = "免费排队稍后生成这张图像，或升级订阅立即生成。"
const imageTechnicalToolFixture = "We experienced an error when generating images. Before doing anything else, please explicitly explain to the user that you were unable to generate images because of this. DO NOT UNDER ANY CIRCUMSTANCES retry generating images until a new request is given."

func operationalFixture(kind string) map[string]any {
	switch kind {
	case "rpc", "runtime":
		name, text := "RPCError", "Encountered exception: <class 'temporalio.service.RPCError'>."
		if kind == "runtime" {
			name, text = "RuntimeError", "Encountered exception: <class 'RuntimeError'>."
		}
		msg := toolLimitMessage(text)
		obj(msg["content"])["name"] = name
		return msg
	case "assistant":
		return finalDiagnosticMessage("抱歉，图片生成过程中发生了技术错误，本次未能成功生成插画。请稍后重试。")
	case "queue":
		return missingTargetMessage(imageFreeQueueFixture)
	case "assistant-queue":
		return finalDiagnosticMessage(imageFreeQueueFixture)
	default:
		return missingTargetMessage(imageTechnicalToolFixture)
	}
}

func TestImageOperationalFailureClassification(t *testing.T) {
	for _, kind := range []string{"rpc", "runtime", "tool-text", "assistant", "queue", "assistant-queue"} {
		t.Run(kind, func(t *testing.T) {
			msg := operationalFixture(kind)
			before := time.Now()
			err := imageToolFailure(msg)
			if err == nil || err.Status != 502 || !err.Retry || err.Penalty != 0 || err.Invalidate {
				t.Fatalf("wrong account action: %+v", err)
			}
			if strings.Contains(kind, "queue") {
				if err.Code != "upstream_rate_limited" || !err.RateLimited || err.RateLimitReason != "image_free_queue" || err.RateLimitSource != "default" || err.RateLimitedUntil.Before(before.Add(59*time.Second)) || err.RateLimitedUntil.After(before.Add(61*time.Second)) {
					t.Fatalf("queue is not temporary rate limit: %+v", err)
				}
			} else if err.Code != upstreamImageErrorCode || err.RateLimited || err.Cooldown != 0 {
				t.Fatalf("technical error penalized/rate-limited account: %+v", err)
			}
			var raw map[string]any
			if json.Unmarshal(err.rawResponse, &raw) != nil || raw["status"] != "finished_successfully" {
				t.Fatal("original tool reply missing")
			}
		})
	}
	for _, kind := range []string{"tool-text", "assistant", "queue", "assistant-queue", "runtime"} {
		for _, field := range []string{"user", "partial", "quote", "code", "hidden", "analysis", "recipient"} {
			t.Run(kind+"/ignore-"+field, func(t *testing.T) {
				msg := operationalFixture(kind)
				switch field {
				case "user":
					obj(msg["author"])["role"] = "user"
				case "partial":
					msg["status"] = "in_progress"
				case "quote", "code":
					content := obj(msg["content"])
					text := firstString(content["text"])
					if text == "" {
						for _, part := range array(content["parts"]) {
							text += str(part)
						}
					}
					content["content_type"] = "text"
					delete(content, "text")
					delete(content, "name")
					if field == "quote" {
						text = "> " + text
					} else {
						text = "~~~text\n" + text + "\n~~~"
					}
					content["parts"] = []any{text}
				default:
					// Tool commentary/error diagnostics are internal by design; visibility applies to assistant finals.
					if str(obj(msg["author"])["role"]) != "assistant" {
						return
					}
					switch field {
					case "hidden":
						msg["metadata"] = map[string]any{"is_visually_hidden_from_conversation": true}
					case "analysis":
						msg["channel"] = "analysis"
					case "recipient":
						msg["recipient"] = "image_gen"
					}
				}
				if err := imageToolFailure(msg); err != nil {
					t.Fatalf("misclassified %s: %+v", field, err)
				}
			})
		}
	}
	for _, text := range []string{"图中添加文字：We experienced an error when generating images.", "图片生成没有发生技术错误，可以继续生成。", "例如：抱歉，图片生成发生了技术错误。"} {
		if imageToolFailure(finalDiagnosticMessage(text)) != nil {
			t.Fatalf("ordinary text classified: %q", text)
		}
	}
}

func TestImageOperationalFailuresSkipPollingAndSwitchSafely(t *testing.T) {
	for _, kind := range []string{"rpc", "runtime", "tool-text", "assistant", "queue"} {
		for _, source := range []string{"stream", "split", "conversation", "task"} {
			t.Run(kind+"/"+source, func(t *testing.T) {
				c := testConfig(t)
				c.SwitchRetries = 1
				c.PollTimeout = 2 * time.Second
				var polls atomic.Int64
				m := recoveryUpstream(t, func(m *mockUpstream, w http.ResponseWriter, r *http.Request) bool {
					if r.Header.Get("Authorization") != "Bearer token-0" {
						return false
					}
					switch r.URL.Path {
					case "/backend-api/f/conversation":
						m.starts.Add(1)
						w.Header().Set("Content-Type", "text/event-stream")
						fmt.Fprint(w, "data: {\"conversation_id\":\"operational\"}\n\n")
						if source == "stream" {
							fmt.Fprintf(w, "data: %s\n\n", compactJSON(map[string]any{"message": operationalFixture(kind)}))
						}
						if source == "split" {
							msg := operationalFixture(kind)
							msg["status"] = "in_progress"
							fmt.Fprintf(w, "data: %s\n\n", compactJSON(map[string]any{"message": msg}))
							fmt.Fprintf(w, "data: %s\n\n", compactJSON(map[string]any{"p": "/message/status", "o": "replace", "v": "finished_successfully"}))
						}
						io.WriteString(w, "data: [DONE]\n\n")
						return true
					case "/backend-api/conversation/operational":
						polls.Add(1)
						if source == "conversation" {
							sendJSON(w, 200, map[string]any{"message": operationalFixture(kind)})
						} else {
							sendJSON(w, 200, map[string]any{})
						}
						return true
					case "/backend-api/tasks":
						polls.Add(1)
						if source == "task" {
							sendJSON(w, 200, map[string]any{"tasks": []any{map[string]any{"conversation_id": "operational", "image_gen_message": operationalFixture(kind)}}})
						} else {
							sendJSON(w, 200, map[string]any{})
						}
						return true
					}
					return false
				})
				accounts := testAccounts(2)
				quota := float64(10)
				accounts[0].Quota = &quota
				e, n, store := recoveryEngine(t, m, c, accounts)
				_, done, err := e.Submit(context.Background(), Request{N: 1, Prompt: "fixture", Quality: "auto"})
				if err != nil {
					t.Fatal(err)
				}
				result := awaitRecoveryResult(t, done)
				attempts := <-store.attempts
				want := upstreamImageErrorCode
				if kind == "queue" {
					want = "upstream_rate_limited"
				}
				if result.err != nil || len(attempts) != 2 || attempts[0].Code != want || attempts[1].Code != "" {
					t.Fatalf("switch failed: %v %+v", result.err, attempts)
				}
				first, _ := e.Pool.Get(attempts[0].AccountID)
				if !first.Enabled || first.Score != 50 || first.Quota == nil || *first.Quota != 10 {
					t.Fatalf("damaged account: %+v", first)
				}
				if first.RateLimitedUntil.After(time.Now()) != (kind == "queue") {
					t.Fatal("wrong queue cooling", first)
				}
				if source == "stream" || source == "split" {
					if polls.Load() != 0 || attempts[0].Diagnostics.Poll != nil {
						t.Fatal("definitive failure entered polling")
					}
				} else if attempts[0].Diagnostics.Poll == nil || attempts[0].Diagnostics.Poll.DurationMS >= 1000 {
					t.Fatal("definitive failure wasted polling budget")
				}
				if attempts[0].RawResponse == "" {
					t.Fatal("lost upstream response")
				}
				assertRecoverySlotsReleased(t, e, n)
			})
		}
	}
}

func TestImageOperationalErrorStillPrefersLaterImage(t *testing.T) {
	c := testConfig(t)
	m := recoveryUpstream(t, func(_ *mockUpstream, w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/backend-api/f/conversation" {
			return false
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, msg := range []map[string]any{operationalFixture("runtime"), imageRefMessage("tool", "file-service://file_mock")} {
			fmt.Fprintf(w, "data: %s\n\n", compactJSON(map[string]any{"message": msg}))
		}
		io.WriteString(w, "data: [DONE]\n\n")
		return true
	})
	e, n, store := recoveryEngine(t, m, c, testAccounts(1))
	_, done, err := e.Submit(context.Background(), Request{N: 1, Prompt: "fixture", Quality: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	result := awaitRecoveryResult(t, done)
	attempts := <-store.attempts
	if result.err != nil || len(attempts) != 1 || attempts[0].Code != "" {
		t.Fatalf("later image discarded: %v %+v", result.err, attempts)
	}
	assertRecoverySlotsReleased(t, e, n)
}

func TestImageOperationalFailureKeepsSpecificToolEvidenceAndRetryBound(t *testing.T) {
	state := streamState{}
	state.consumeImageMessage(operationalFixture("rpc"))
	state.consumeImageMessage(operationalFixture("assistant"))
	if state.ToolError == nil || !strings.Contains(string(state.ToolError.rawResponse), "temporalio.service.RPCError") {
		t.Fatal("final apology replaced tool exception")
	}
	c := testConfig(t)
	c.SwitchRetries = 1
	var polls atomic.Int64
	m := recoveryUpstream(t, func(m *mockUpstream, w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/backend-api/f/conversation" {
			m.starts.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", compactJSON(map[string]any{"conversation_id": "failed-tools", "message": operationalFixture("runtime")}))
			return true
		}
		if strings.HasPrefix(r.URL.Path, "/backend-api/conversation/") || r.URL.Path == "/backend-api/tasks" {
			polls.Add(1)
		}
		return false
	})
	e, n, store := recoveryEngine(t, m, c, testAccounts(3))
	_, done, err := e.Submit(context.Background(), Request{N: 1, Prompt: "fixture", Quality: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	result := awaitRecoveryResult(t, done)
	attempts := <-store.attempts
	if result.err == nil || result.err.Code != upstreamImageErrorCode || len(attempts) != 2 || m.starts.Load() != 2 || polls.Load() != 0 {
		t.Fatalf("retry limit lost: %v %+v", result.err, attempts)
	}
	for _, attempt := range attempts {
		a, _ := e.Pool.Get(attempt.AccountID)
		if !a.Enabled || a.Score != 50 {
			t.Fatal("account damaged", a)
		}
	}
	assertRecoverySlotsReleased(t, e, n)
}
