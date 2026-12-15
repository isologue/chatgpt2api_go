package core

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type accountTestCall struct{ kind, account string }
type accountCapabilityGenerator struct {
	config Config
	calls  chan accountTestCall
	err    error
	wait   bool
}

func (g *accountCapabilityGenerator) call(ctx context.Context, kind string, account Account) error {
	g.calls <- accountTestCall{kind, account.ID}
	if g.wait {
		<-ctx.Done()
		return ctx.Err()
	}
	return g.err
}
func (g *accountCapabilityGenerator) Generate(ctx context.Context, account Account, _ Request, _ map[string]float64) ([]Artifact, error) {
	if err := g.call(ctx, "image", account); err != nil {
		return nil, err
	}
	name := "account-test.png"
	if err := os.WriteFile(filepath.Join(g.config.ImageDir, name), tinyPNG(), 0600); err != nil {
		return nil, err
	}
	return []Artifact{{Name: name}}, nil
}
func (g *accountCapabilityGenerator) Text(ctx context.Context, account Account, in textInput, _ map[string]float64, _ func(string) error) (textResult, error) {
	kind := "chat"
	if in.Search {
		kind = "search"
	}
	return textResult{Text: "当前账号的测试文本"}, g.call(ctx, kind, account)
}
func (g *accountCapabilityGenerator) Speech(ctx context.Context, account Account, _ speechInput, _ map[string]float64) (speechResult, error) {
	if err := g.call(ctx, "speech", account); err != nil {
		return speechResult{}, err
	}
	path := filepath.Join(g.config.ImageDir, "speech-test.mp3")
	clip := audioTestBytes()
	if err := os.WriteFile(path, clip, 0600); err != nil {
		return speechResult{}, err
	}
	return speechResult{Path: path, Size: int64(len(clip)), ContentType: "audio/mpeg", cleanup: func() { os.Remove(path) }}, nil
}
func (g *accountCapabilityGenerator) Transcribe(ctx context.Context, account Account, _ audioInput, _ map[string]float64) (textResult, error) {
	return textResult{Text: "当前账号的转写文本"}, g.call(ctx, "transcription", account)
}

type accountTestLogRecord struct {
	id       string
	req      Request
	attempts []Attempt
}
type accountTestLogStore struct {
	*captureTestStore
	records chan accountTestLogRecord
}

func (s *accountTestLogStore) Log(ctx context.Context, id string, req Request, attempts []Attempt, ae *APIError, elapsed time.Duration) error {
	s.records <- accountTestLogRecord{id, req, attempts}
	return s.memoryStore.Log(ctx, id, req, attempts, ae, elapsed)
}
func newAccountCapabilityFixture(t *testing.T) (*Engine, *accountCapabilityGenerator, *accountTestLogStore, http.Handler) {
	t.Helper()
	c := testConfig(t)
	accounts := testAccounts(2)
	accounts[0].Score, accounts[1].Score = 100, 20
	accounts[1].GroupID, accounts[1].GroupName = "test-group", "测试时分组"
	gen := &accountCapabilityGenerator{config: c, calls: make(chan accountTestCall, 20)}
	store := &accountTestLogStore{captureTestStore: &captureTestStore{memoryStore: newMemoryStore(), payloads: map[string]payloadRecord{}}, records: make(chan accountTestLogRecord, 20)}
	e := NewEngine(c, NewPool(accounts, 1), store, gen)
	t.Cleanup(e.Close)
	return e, gen, store, NewHandler(e)
}

func TestAccountCapabilityMetadataAuthorizationAndSecrets(t *testing.T) {
	e, _, _, h := newAccountCapabilityFixture(t)
	for _, path := range []string{"/admin/accounts/a-1/test", "/admin/accounts/a-1/test/image"} {
		method := "GET"
		if strings.HasSuffix(path, "/image") {
			method = "POST"
		}
		for _, key := range []string{"", e.Config.APIKey} {
			if w := requestJSON(t, h, method, path, `{}`, key); w.Code != 401 {
				t.Fatalf("non-admin admitted: %d %s", w.Code, w.Body.String())
			}
		}
	}
	w := requestJSON(t, h, "GET", "/admin/accounts/a-1/test", "", e.Config.AdminKey)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "测试时分组") {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, secret := range []string{"token-1", "access_token", "refresh_token", "password", e.Config.AdminKey, e.Config.APIKey} {
		if strings.Contains(w.Body.String(), secret) {
			t.Fatal("metadata leaked credentials", secret)
		}
	}
	e.Pool.UpdateRouting("a-1", "codex", "plus")
	w = requestJSON(t, h, "GET", "/admin/accounts/a-1/test", "", e.Config.AdminKey)
	var options struct{ Capabilities []accountTestCapability }
	if json.Unmarshal(w.Body.Bytes(), &options) != nil || len(options.Capabilities) != 6 {
		t.Fatal(w.Body.String())
	}
	for _, item := range options.Capabilities {
		if item.Enabled != (item.ID == "image" || item.ID == "edit") {
			t.Fatal("Codex capability incorrectly advertised", item)
		}
	}
	w = requestJSON(t, h, "POST", "/admin/accounts/a-1/test/speech", `{"input":"hello"}`, e.Config.AdminKey)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "account_test_unavailable") {
		t.Fatal("Codex must not fall back to Web audio", w.Code, w.Body.String())
	}
}

func TestAccountCapabilitiesUseOnlySpecifiedAccountAndNormalLogs(t *testing.T) {
	audioServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write(audioTestBytes())
	}))
	defer audioServer.Close()
	for _, kind := range []string{"image", "edit", "chat", "search", "speech", "transcription"} {
		t.Run(kind, func(t *testing.T) {
			e, gen, store, h := newAccountCapabilityFixture(t)
			var body string
			switch kind {
			case "image":
				body = `{"prompt":"test","n":1,"response_format":"url"}`
			case "edit":
				body = `{"prompt":"edit","images":[{"image_url":"data:image/png;base64,` + base64.StdEncoding.EncodeToString(tinyPNG()) + `"}]}`
			case "chat":
				body = `{"model":"auto","messages":[{"role":"user","content":"test"}]}`
			case "search":
				body = `{"model":"auto","prompt":"search"}`
			case "speech":
				body = `{"input":"你好","response_format":"mp3"}`
			case "transcription":
				body = `{"file_url":"` + audioServer.URL + `/clip.wav"}`
			}
			w := requestJSON(t, h, "POST", "/admin/accounts/a-1/test/"+kind, body, e.Config.AdminKey)
			if w.Code != 200 {
				t.Fatal(w.Code, w.Body.String())
			}
			call := <-gen.calls
			if call.account != "a-1" || len(gen.calls) != 0 {
				t.Fatal("wrong account or extra call", call)
			}
			record := <-store.records
			if record.req.apiKeyName != "账号能力测试" || len(record.attempts) != 1 || record.attempts[0].AccountID != "a-1" || record.attempts[0].GroupName != "测试时分组" {
				t.Fatal("missing account test log", record)
			}
			if w.Header().Get("X-Request-ID") != record.id {
				t.Fatal("missing log navigation identifier", w.Header())
			}
			if kind == "speech" && !bytes.Equal(w.Body.Bytes(), audioTestBytes()) {
				t.Fatal("binary audio changed")
			}
			payload := store.payloads[record.id+"create"]
			if !bytes.Equal(payload.Request, []byte(body)) || payload.Status != 200 {
				t.Fatal("test did not reuse exact wire logging", payload)
			}
			if e.Pool.Snapshot()["used_slots"] != 0 || e.textSlots.Used() != 0 {
				t.Fatal("slot leak")
			}
		})
	}
}

func TestAccountCapabilityFailureDoesNotSwitch(t *testing.T) {
	for _, kind := range []string{"image", "chat", "speech"} {
		t.Run(kind, func(t *testing.T) {
			e, gen, store, h := newAccountCapabilityFixture(t)
			gen.err = RetryError("upstream_fixture_failed", "模拟上游失败")
			body := `{"prompt":"test"}`
			if kind == "chat" {
				body = `{"messages":[{"role":"user","content":"hi"}]}`
			} else if kind == "speech" {
				body = `{"input":"hello"}`
			}
			w := requestJSON(t, h, "POST", "/admin/accounts/a-1/test/"+kind, body, e.Config.AdminKey)
			if w.Code != 502 || !strings.Contains(w.Body.String(), "upstream_fixture_failed") {
				t.Fatal(w.Code, w.Body.String())
			}
			record := <-store.records
			if len(record.attempts) != 1 || record.attempts[0].AccountID != "a-1" || len(gen.calls) != 1 {
				t.Fatal("test switched accounts", record)
			}
			untouched, _ := e.Pool.Get("a-0")
			if untouched.CallSuccessCount != 0 || untouched.CallFailureCount != 0 || untouched.Score != 100 {
				t.Fatal("unrelated account affected")
			}
		})
	}
}

func TestAccountCapabilityRejectsAsyncReplayAndPrivateFieldInjection(t *testing.T) {
	e, gen, _, h := newAccountCapabilityFixture(t)
	for _, body := range []string{`{"async":true}`, `{"stream":true}`, `{"stream":"false"}`, `{"n":2}`, `[]`, `{} {}`} {
		w := requestJSON(t, h, "POST", "/admin/accounts/a-1/test/image", body, e.Config.AdminKey)
		if w.Code != 400 {
			t.Fatal("invalid test accepted", body, w.Code)
		}
	}
	if len(gen.calls) != 0 {
		t.Fatal("validation called upstream")
	}
	r := httptest.NewRequest("POST", "/v1/images/generations", strings.NewReader(`{"prompt":"hi","accountID":"a-1","account_id":"a-1","AccountID":"a-1"}`))
	r.Header.Set("Authorization", "Bearer "+e.Config.APIKey)
	r.Header.Set("X-Account-ID", "a-1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 || (<-gen.calls).account != "a-0" {
		t.Fatal("public caller was able to pin an account", w.Code, w.Body.String())
	}
	// 指定测试的幂等键不复用其他请求，且测试 ID 不能被 JSON 中另一个账号覆盖。
	r = httptest.NewRequest("POST", "/admin/accounts/a-1/test/image", strings.NewReader(`{"prompt":"hi","account_id":"a-0"}`))
	r.Header.Set("Authorization", "Bearer "+e.Config.AdminKey)
	r.Header.Set("Idempotency-Key", "same-id")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 || (<-gen.calls).account != "a-1" {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestAccountCapabilityCancellationReleasesSlots(t *testing.T) {
	for _, kind := range []string{"image", "chat"} {
		t.Run(kind, func(t *testing.T) {
			e, gen, _, h := newAccountCapabilityFixture(t)
			gen.wait = true
			body := `{"prompt":"test"}`
			if kind == "chat" {
				body = `{"messages":[{"role":"user","content":"hi"}]}`
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			r := httptest.NewRequest("POST", "/admin/accounts/a-1/test/"+kind, strings.NewReader(body)).WithContext(ctx)
			r.Header.Set("Authorization", "Bearer "+e.Config.AdminKey)
			done := make(chan struct{})
			go func() { h.ServeHTTP(httptest.NewRecorder(), r); close(done) }()
			select {
			case call := <-gen.calls:
				if call.account != "a-1" {
					t.Fatal(call)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("test did not start")
			}
			blocked := requestJSON(t, h, "POST", "/admin/accounts/a-1/test/"+kind, body, e.Config.AdminKey)
			if blocked.Code != 429 || !strings.Contains(blocked.Body.String(), "account_slots_full") {
				t.Fatal("test bypassed busy account", blocked.Code, blocked.Body.String())
			}
			cancel()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("cancel did not terminate request")
			}
			deadline := time.Now().Add(2 * time.Second)
			for e.Pool.Snapshot()["used_slots"] != 0 && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			if e.Pool.Snapshot()["used_slots"] != 0 {
				t.Fatal("cancel leaked account slot")
			}
		})
	}
}

func TestAccountCapabilityHonorsNormalImageAdmission(t *testing.T) {
	c := testConfig(t)
	c.Workers, c.QueueSize = 1, 0
	gen := &accountCapabilityGenerator{config: c, calls: make(chan accountTestCall, 4), wait: true}
	e := NewEngine(c, NewPool(testAccounts(2), 1), newMemoryStore(), gen)
	defer e.Close()
	h := NewHandler(e)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := httptest.NewRequest("POST", "/admin/accounts/a-1/test/image", strings.NewReader(`{"prompt":"hi"}`)).WithContext(ctx)
	r.Header.Set("Authorization", "Bearer "+c.AdminKey)
	done := make(chan struct{})
	go func() { h.ServeHTTP(httptest.NewRecorder(), r); close(done) }()
	select {
	case <-gen.calls:
	case <-time.After(2 * time.Second):
		t.Fatal("test did not acquire normal worker")
	}
	for _, call := range []struct{ path, key string }{
		{"/admin/accounts/a-0/test/image", c.AdminKey},
		{"/v1/images/generations", c.APIKey},
	} {
		w := requestJSON(t, h, "POST", call.path, `{"prompt":"hi"}`, call.key)
		if w.Code != 429 || !strings.Contains(w.Body.String(), "image_queue_full") {
			t.Fatal("account test bypassed shared admission", w.Code, w.Body.String())
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("cancel did not finish")
	}
}

func TestAccountCapabilityModelsAndSessionOrigin(t *testing.T) {
	e, gen, _, h := newAccountCapabilityFixture(t)
	login := httptest.NewRequest("POST", "/admin/session", strings.NewReader(`{"key":"`+e.Config.AdminKey+`"}`))
	login.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, login)
	if w.Code != 200 || len(w.Result().Cookies()) == 0 {
		t.Fatal("fixture session login failed", w.Code, w.Body.String())
	}
	r := httptest.NewRequest("POST", "/admin/accounts/a-1/test/image", strings.NewReader(`{"prompt":"hi"}`))
	r.AddCookie(w.Result().Cookies()[0])
	r.Header.Set("Origin", "https://unrelated.invalid")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 403 || len(gen.calls) != 0 {
		t.Fatal("cross-origin admin test allowed", w.Code, w.Body.String())
	}
	state := *e.models.state.Load()
	state.Mappings = []modelMapping{{PublicID: "chat-only", UpstreamID: "upstream-chat", Enabled: true, Capabilities: []string{"chat"}}}
	reconcileMappings(&state)
	e.models.state.Store(&state)
	w = requestJSON(t, h, "POST", "/admin/accounts/a-1/test/image", `{"prompt":"hi"}`, e.Config.AdminKey)
	if w.Code != 400 || len(gen.calls) != 0 {
		t.Fatal("unavailable model capability called upstream", w.Code, w.Body.String())
	}
	w = requestJSON(t, h, "GET", "/admin/accounts/a-1/test", "", e.Config.AdminKey)
	if !strings.Contains(w.Body.String(), "chat-only") || strings.Contains(w.Body.String(), "upstream-chat") {
		t.Fatal("metadata did not use public model mapping", w.Body.String())
	}
}

func TestPostgresAccountCapabilityLogPayloadAndGroup(t *testing.T) {
	pg := featureDB(t)
	ctx := context.Background()
	if _, err := pg.db.Exec(ctx, "INSERT INTO core_account_groups(id,name)VALUES('capability-test-group','能力测试分组') ON CONFLICT(id) DO UPDATE SET name=EXCLUDED.name"); err != nil {
		t.Fatal(err)
	}
	accounts, err := pg.InsertManagedAccounts(context.WithValue(ctx, importScopeKey{}, &accountImportScope{GroupID: "capability-test-group"}), testAccounts(2))
	if err != nil || len(accounts) != 2 {
		t.Fatal("account fixture import failed", err)
	}
	c := testConfig(t)
	gen := &accountCapabilityGenerator{config: c, calls: make(chan accountTestCall, 4)}
	e := NewEngine(c, NewPool(accounts, 1), pg, gen)
	defer e.Close()
	body := `{"prompt":"current account test","response_format":"b64_json"}`
	w := requestJSON(t, NewHandler(e), "POST", "/admin/accounts/"+accounts[1].ID+"/test/image", body, c.AdminKey)
	if w.Code != 200 || (<-gen.calls).account != accounts[1].ID {
		t.Fatal("wrong database-backed execution", w.Code, w.Body.String())
	}
	id := w.Header().Get("X-Request-ID")
	var attempts []Attempt
	var raw []byte
	var keyName string
	if err := pg.db.QueryRow(ctx, "SELECT attempts,api_key_name FROM core_requests WHERE id=$1", id).Scan(&raw, &keyName); err != nil {
		t.Fatal(err)
	}
	if json.Unmarshal(raw, &attempts) != nil || len(attempts) != 1 || attempts[0].AccountID != accounts[1].ID || attempts[0].GroupName != "能力测试分组" || keyName != "账号能力测试" {
		t.Fatal("database lost test source or account/group snapshot", string(raw), keyName)
	}
	payload, err := pg.ReadPayload(ctx, id, "create")
	if err != nil || !bytes.Equal(payload.Request, []byte(body)) || payload.Status != 200 {
		t.Fatal("database lost original test request", payload, err)
	}
	response, err := os.ReadFile(filepath.Join(c.ImageDir, ".request-logs", payload.File))
	if err != nil || !bytes.Equal(response, w.Body.Bytes()) {
		t.Fatal("logged response differs from test result", err)
	}
}

func TestSpecificAccountSelectionHonorsStateAndSharedIndexes(t *testing.T) {
	for _, name := range []string{"disabled", "quota", "cooling", "rate_limit", "deleted", "missing_credentials"} {
		t.Run(name, func(t *testing.T) {
			accounts := testAccounts(2)
			zero := 0.0
			switch name {
			case "disabled":
				accounts[1].Enabled = false
			case "quota":
				accounts[1].Quota = &zero
			case "cooling":
				accounts[1].AvailableAt = time.Now().Add(time.Minute)
			case "rate_limit":
				accounts[1].RateLimitedUntil = time.Now().Add(time.Minute)
			case "missing_credentials":
				accounts[1].AccessToken = ""
			}
			p := NewPool(accounts, 1)
			if name == "deleted" {
				p.Remove("a-1")
			}
			sel := AccountSelector{AccountID: "a-1"}
			if _, ok := p.AcquireWithSelector(nil, sel); ok || p.specificAcquireError(sel, true) == nil {
				t.Fatal("unavailable account admitted", name)
			}
			if p.Snapshot()["used_slots"] != 0 {
				t.Fatal("rejection changed usage")
			}
		})
	}
	p := NewPool(testAccounts(2), 1)
	sel := AccountSelector{AccountID: "a-1"}
	for range 8 {
		if _, ok := p.AcquireWithSelector(nil, sel); !ok {
			t.Fatal("specific image acquisition failed")
		}
		if _, ok := p.acquireTextWithSelector(nil, false, sel); ok {
			t.Fatal("text ignored image-held account slot")
		}
		p.Release("a-1", nil)
		if _, ok := p.acquireTextWithSelector(nil, false, sel); !ok {
			t.Fatal("specific text acquisition failed")
		}
		if _, ok := p.AcquireWithSelector(nil, sel); ok {
			t.Fatal("image ignored text-held account slot")
		}
		p.ReleaseText("a-1", nil)
		if p.Snapshot()["available_slots"] != 2 || p.ready.Len() != 2 || p.textReady.Len() != 2 {
			t.Fatal("shared indexes or slot counts corrupted", p.Snapshot())
		}
	}
	if _, ok := p.AcquireWithSelector(map[string]bool{"a-1": true}, sel); ok {
		t.Fatal("ignored excluded account")
	}
	if _, ok := p.acquireTextWithSelector(nil, true, sel); ok {
		t.Fatal("ignored paid-only selector")
	}
}

// 编译期保证测试生成器覆盖所有已接通能力，真实上游不参与此回归。
var (
	_ Generator        = (*accountCapabilityGenerator)(nil)
	_ textGenerator    = (*accountCapabilityGenerator)(nil)
	_ audioSpeaker     = (*accountCapabilityGenerator)(nil)
	_ audioTranscriber = (*accountCapabilityGenerator)(nil)
)
