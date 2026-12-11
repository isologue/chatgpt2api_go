package core

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const missingReferenceExplanationFixture = "当前仅收到 img_04（咖啡主题参考图），未收到必需的 **img_06 饮水机产品参考图**。\n\n按照你的产品锁定要求，不能用 img_04 推断或生成饮水机实体，否则可能造成产品外观、结构和配色失真。\n\n请上传 **img_06 饮水机原图**。收到后再按指定要求生成 1024×1024 高清日式生活方式信息图，并严格排查产品表面的 Logo、商标及阴刻文字。"

func TestImageTargetMissingVisibleExplanation(t *testing.T) {
	for _, text := range []string{missingReferenceExplanationFixture, missingReferenceExplanationFixture + "\n\n" + strings.Repeat("请确保上传正确的产品原图。", 1000)} {
		msg := finalDiagnosticMessage(" \n" + text + "\n ")
		msg["metadata"] = map[string]any{"internal_token": "private-metadata-token", "analysis": "private-hidden-reasoning"}
		internal := imageToolFailure(msg)
		if internal == nil {
			t.Fatal("missing-reference reply was not classified")
		}
		originalRaw := string(internal.rawResponse)
		want := imageTargetMissingMessage + "\n\n上游说明：\n" + text
		public := callerFacingError(internal)
		if public.Status != 400 || public.Code != "image_generation_failed" || public.Message != want || public.Retry || public.Penalty != 0 || public.Cooldown != 0 || public.Invalidate {
			t.Fatalf("unexpected public error: %+v", public)
		}
		if internal.Code != "image_target_missing" || string(internal.rawResponse) != originalRaw || !strings.Contains(originalRaw, "private-metadata-token") {
			t.Fatal("internal classification or original evidence changed")
		}
		w := httptest.NewRecorder()
		sendError(w, public)
		var body struct{ Error map[string]any }
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if w.Code != 400 || len(body.Error) != 2 || body.Error["message"] != want || strings.Contains(w.Body.String(), "private-") {
			t.Fatal("visible reply was truncated or internal fields leaked")
		}
		// Existing task persistence only serializes code/message, not rawResponse.
		raw, err := json.Marshal(internal)
		if err != nil {
			t.Fatal(err)
		}
		var restored APIError
		if err = json.Unmarshal(raw, &restored); err != nil {
			t.Fatal(err)
		}
		if len(restored.rawResponse) != 0 || callerFacingError(&restored).Message != want {
			t.Fatal("explanation was lost after task serialization")
		}
		if callerFacingError(public).Message != want {
			t.Fatal("public mapping appended the explanation twice")
		}
	}
}

func TestImageTargetMissingDoesNotExposeInternalMessages(t *testing.T) {
	for _, kind := range []string{"tool", "analysis", "hidden", "recipient", "system-error"} {
		t.Run(kind, func(t *testing.T) {
			msg := finalDiagnosticMessage(missingTargetFixture)
			msg["metadata"] = map[string]any{"is_error": true}
			switch kind {
			case "tool":
				obj(msg["author"])["role"] = "tool"
			case "analysis":
				msg["channel"] = "analysis"
			case "hidden":
				obj(msg["metadata"])["is_visually_hidden_from_conversation"] = true
			case "recipient":
				msg["recipient"] = "image_gen"
			case "system-error":
				obj(msg["content"])["content_type"] = "system_error"
			}
			internal := imageToolFailure(msg)
			if internal == nil || callerFacingError(internal).Message != imageTargetMissingMessage {
				t.Fatalf("internal tool/hidden response was exposed: %+v", internal)
			}
		})
	}
	for _, message := range []string{"", imageTargetMissingMessage, "private legacy error details"} {
		internal := Err(400, "image_target_missing", message)
		internal.rawResponse = compactJSON(finalDiagnosticMessage(missingReferenceExplanationFixture))
		if callerFacingError(internal).Message != imageTargetMissingMessage {
			t.Fatal("legacy error leaked raw response or arbitrary internal details")
		}
	}
	unrelated := RetryError("no_image_generated", "other upstream error")
	unrelated.rawResponse = compactJSON(finalDiagnosticMessage(missingReferenceExplanationFixture))
	if callerFacingError(unrelated) != unrelated {
		t.Fatal("unrelated error was changed")
	}
}

func TestImageTargetMissingStoredQueryAndReplay(t *testing.T) {
	testImageTargetMissingStoredQueryAndReplay(t, newMemoryStore())
}

func TestPostgresImageTargetMissingStoredQueryAndReplay(t *testing.T) {
	testImageTargetMissingStoredQueryAndReplay(t, featureDB(t))
}

func testImageTargetMissingStoredQueryAndReplay(t *testing.T, store Store) {
	t.Helper()
	c := testConfig(t)
	e := NewEngine(c, NewPool(nil, 1), store, nil)
	defer e.Close()
	handler := NewHandler(e)
	for _, legacy := range []bool{false, true} {
		internal := imageToolFailure(finalDiagnosticMessage(missingReferenceExplanationFixture))
		want := imageTargetMissingMessage + "\n\n上游说明：\n" + missingReferenceExplanationFixture
		id := "task_missing_explanation"
		if legacy {
			id += "_legacy"
			internal = Err(400, "image_target_missing", imageTargetMissingMessage)
			want = imageTargetMissingMessage
		}
		if err := store.CreateTask(context.Background(), Task{ID: id, Created: time.Now(), Status: "queued", Request: Request{N: 1, Async: true}}); err != nil {
			t.Fatal(err)
		}
		if err := store.TaskState(context.Background(), id, "failed", nil, internal); err != nil {
			t.Fatal(err)
		}
		stored, err := store.GetTask(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		originalMessage := stored.Error.Message
		response := requestJSON(t, handler, "GET", "/v1/images/tasks/"+id, "", c.APIKey)
		var body map[string]any
		if err = json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if response.Code != 200 || body["status"] != "failed" || obj(body["error"])["message"] != want {
			t.Fatalf("wrong async task response: %d %s", response.Code, response.Body.String())
		}
		// A synchronous idempotency replay must use the same public error mapping.
		replay := httptest.NewRecorder()
		(&API{Engine: e}).replayGeneration(replay, httptest.NewRequest("POST", "/v1/images/generations", nil), stored)
		if err = json.Unmarshal(replay.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if replay.Code != 400 || obj(body["error"])["code"] != "image_generation_failed" || obj(body["error"])["message"] != want {
			t.Fatalf("wrong replay response: %d %s", replay.Code, replay.Body.String())
		}
		if stored.Error.Code != "image_target_missing" || stored.Error.Message != originalMessage {
			t.Fatal("stored error was mutated")
		}
	}
}
