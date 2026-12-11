package core

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInputDownloadDiagnosticPhases(t *testing.T) {
	for _, phase := range []string{"queue", "headers", "read", "complete", "http_error"} {
		t.Run(phase, func(t *testing.T) {
			c := testConfig(t)
			c.DownloadTimeout = 150 * time.Millisecond
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch phase {
				case "headers":
					<-r.Context().Done()
				case "read":
					w.WriteHeader(200)
					w.(http.Flusher).Flush()
					<-r.Context().Done()
				case "http_error":
					w.WriteHeader(503)
				default:
					if r.URL.Path == "/redirect" {
						http.Redirect(w, r, "/image.png?secret=must-not-be-logged", 302)
						return
					}
					w.Write(tinyPNG())
				}
			}))
			defer origin.Close()
			pool := NewPool(testAccounts(1), 1)
			s := newMemoryStore()
			n, err := NewNative(c, pool, s)
			if err != nil {
				t.Fatal(err)
			}
			defer n.Close()
			a := &API{Engine: &Engine{Generator: n}}
			capture := &wireCapture{}
			ctx := context.WithValue(context.WithValue(context.Background(), configKey{}, c), wireCaptureKey{}, capture)
			if phase == "queue" {
				n.downloads.Resize(1)
				if err = n.downloads.Acquire(ctx); err != nil {
					t.Fatal(err)
				}
				defer n.downloads.Release()
			}
			_, err = a.downloadEditInput(ctx, origin.URL+"/redirect?token=never-log", filepath.Join(t.TempDir(), "image"), c, false, 1<<20)
			if len(capture.inputDownloads) != 1 {
				t.Fatal("diagnostic not captured")
			}
			d := capture.inputDownloads[0]
			expected := phase
			if phase == "http_error" {
				expected = "headers"
			}
			if d.Phase != expected || d.DurationMS < 0 || strings.Contains(d.Host, ":") || strings.Contains(d.Host, "?") {
				t.Fatalf("bad diagnostic: %+v", d)
			}
			if phase == "complete" {
				if err != nil || d.HTTPStatus != 200 || d.Bytes != int64(len(tinyPNG())) || d.Redirects != 1 || d.ErrorCode != "" {
					t.Fatal(d, err)
				}
			} else if phase == "http_error" {
				if err == nil || d.HTTPStatus != 503 || d.ErrorCode != "image_input_download_failed" {
					t.Fatal(d, err)
				}
			} else {
				if err == nil || d.ErrorCode != "image_input_download_timeout" {
					t.Fatal(d, err)
				}
			}
			if phase == "queue" && (d.QueueMS < 50 || d.HeadersMS != 0) {
				t.Fatal(d)
			}
			if phase == "headers" && (d.HeadersMS < 50 || d.ReadMS != 0) {
				t.Fatal(d)
			}
			if phase == "read" && (d.ReadMS < 50 || d.HTTPStatus != 200) {
				t.Fatal(d)
			}
			if n.downloadActive.Load() != 0 || n.downloadWaiting.Load() != 0 {
				t.Fatal("slot leak")
			}
		})
	}
}

func TestRejectedReferenceDownloadHasRequestDiagnostic(t *testing.T) {
	c := testConfig(t)
	store := newRejectedRequestStore()
	e := NewEngine(c, NewPool(testAccounts(1), 1), store, generateFunc(func(context.Context, Account, Request, map[string]float64) ([]Artifact, error) {
		t.Error("rejected request submitted")
		return nil, nil
	}))
	defer e.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer origin.Close()
	body := `{"prompt":"fixture","images":[{"image_url":"` + origin.URL + `/image?signature=secret"}],"async":true}`
	req := httptest.NewRequest("POST", "/v1/images/edits", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.APIKey)
	w := httptest.NewRecorder()
	NewHandler(e).ServeHTTP(w, req)
	if w.Code != 502 {
		t.Fatal(w.Code, w.Body.String())
	}
	store.logMu.Lock()
	defer store.logMu.Unlock()
	if len(store.entries) != 1 || len(store.entries[0].req.inputDownloads) != 1 || len(store.entries[0].attempts) != 0 {
		t.Fatal("missing rejected download log")
	}
	d := store.entries[0].req.inputDownloads[0]
	if d.HTTPStatus != 503 || d.ErrorCode != "image_input_download_failed" {
		t.Fatal(d)
	}
	raw, _ := json.Marshal(d)
	if strings.Contains(string(raw), "signature") {
		t.Fatal("credential query leaked")
	}
}

func TestInputDownloadDiagnosticStoredTaskAndPostgres(t *testing.T) {
	s := featureDB(t)
	ctx := context.Background()
	// 模拟升级前表结构，再运行幂等迁移。
	if _, err := s.db.Exec(ctx, "ALTER TABLE core_requests DROP COLUMN input_downloads"); err != nil {
		t.Fatal(err)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatal("upgrade migration", err)
	}
	d := InputDownloadDiagnostics{Host: "example.test", Phase: "headers", ErrorCode: "image_input_download_timeout", QueueMS: 45, HeadersMS: 14955, DurationMS: 15000}
	req := Request{Model: "gpt-image-2", N: 1, inputDownloads: []InputDownloadDiagnostics{d}}
	raw, err := marshalStoredRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	var restored Request
	if err = unmarshalStoredRequest(raw, &restored); err != nil || len(restored.inputDownloads) != 1 || restored.inputDownloads[0].HeadersMS != 14955 {
		t.Fatal("task restart lost diagnostic", err)
	}
	if err = s.Log(ctx, "diagnostic-test", restored, nil, Err(504, "image_input_download_timeout", "参考图片下载超时"), 15*time.Second); err != nil {
		t.Fatal(err)
	}
	detail, err := s.ConsoleRequest(ctx, "diagnostic-test")
	if err != nil {
		t.Fatal(err)
	}
	downloads := detail["input_downloads"].([]InputDownloadDiagnostics)
	if len(downloads) != 1 || downloads[0].QueueMS != 45 || downloads[0].ErrorCode != d.ErrorCode {
		t.Fatal(downloads)
	}
	list, err := s.ConsoleRequests(ctx, consoleQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(list)
	if strings.Contains(string(raw), "input_downloads") {
		t.Fatal("list included detail payload")
	}
	if err = s.Log(ctx, "old-diagnostic-test", Request{Model: "gpt-image-2", N: 1}, nil, nil, time.Second); err != nil {
		t.Fatal(err)
	}
	detail, err = s.ConsoleRequest(ctx, "old-diagnostic-test")
	if err != nil || len(detail["input_downloads"].([]InputDownloadDiagnostics)) != 0 {
		t.Fatal("old log incompatible", err)
	}
}
