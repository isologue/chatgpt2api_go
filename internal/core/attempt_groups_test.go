package core

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestPoolAccountGroupSnapshotsRemainHistorical(t *testing.T) {
	accounts := testAccounts(1)
	accounts[0].GroupID = "group_a"
	accounts[0].GroupName = "调用时分组 A"
	p := NewPool(accounts, 1)
	first, ok := p.Acquire(nil)
	if !ok {
		t.Fatal("no initial account")
	}
	p.updateAccountGroups([]string{first.ID}, "group_b", "分组 B")
	p.setGroupName("group_a", "A 已改名")
	p.setGroupName("group_b", "B 已改名")
	p.updateAccountGroups([]string{first.ID}, "group_b", "过期的 B 名称")
	p.UpdateCredentials(first)
	if first.GroupID != "group_a" || first.GroupName != "调用时分组 A" {
		t.Fatal("old snapshot changed", first)
	}
	current, _ := p.Get(first.ID)
	if current.GroupID != "group_b" || current.GroupName != "B 已改名" {
		t.Fatal("stale refresh restored group", current)
	}
	p.Release(first.ID, nil)
	next, ok := p.AcquireWithSelector(nil, AccountSelector{GroupID: "group_b"})
	if !ok || next.GroupName != "B 已改名" {
		t.Fatal("group move was not applied to scheduling", next)
	}
	p.Release(next.ID, nil)
	p.Add([]Account{{ID: "new-in-b", Enabled: true, GroupID: "group_b", GroupName: "旧导入快照"}})
	current, _ = p.Get(first.ID)
	if current.GroupName != "B 已改名" {
		t.Fatal("import reverted renamed group")
	}
	plain := NewPool(testAccounts(1), 1)
	a, _ := plain.Acquire(nil)
	if a.GroupID != defaultAccountGroup || a.GroupName != "未分组" {
		t.Fatal("missing default group", a)
	}
}

func TestImageAndTextAttemptSnapshotAtAcquisition(t *testing.T) {
	for _, kind := range []string{"image", "chat", "audio"} {
		t.Run(kind, func(t *testing.T) {
			c := testConfig(t)
			accounts := testAccounts(1)
			accounts[0].GroupID = "group_a"
			accounts[0].GroupName = "调用时分组"
			pool := NewPool(accounts, 1)
			store := &recoveryStore{memoryStore: newMemoryStore(), attempts: make(chan []Attempt, 2)}
			change := func(a Account) {
				if a.GroupName != "调用时分组" {
					t.Error("generator did not receive selected group")
				}
				pool.setGroupName("group_a", "已改名")
				pool.updateAccountGroups([]string{a.ID}, "group_b", "新分组")
			}
			generator := generateFunc(func(_ context.Context, a Account, _ Request, _ map[string]float64) ([]Artifact, error) {
				change(a)
				return []Artifact{{Name: "fixture.png"}}, nil
			})
			engine := NewEngine(c, pool, store, generator)
			defer engine.Close()
			var attempts []Attempt
			if kind == "image" {
				_, attempts, err := engine.generate(context.Background(), Request{N: 1, Prompt: "fixture"})
				if err != nil {
					t.Fatal(err)
				}
				if len(attempts) != 1 || attempts[0].GroupID != "group_a" || attempts[0].GroupName != "调用时分组" {
					t.Fatal("image snapshot changed", attempts)
				}
			} else {
				_, err := engine.runTextOperation(context.Background(), Request{N: 1, requestKind: kind}, AccountSelector{}, func(_ context.Context, a Account, _ map[string]float64, _ func(string) error) (textResult, error) {
					change(a)
					return textResult{Text: "ok"}, nil
				}, nil)
				if err != nil {
					t.Fatal(err)
				}
				select {
				case attempts = <-store.attempts:
				case <-time.After(2 * time.Second):
					t.Fatal("no text/audio log")
				}
				if len(attempts) != 1 || attempts[0].GroupID != "group_a" || attempts[0].GroupName != "调用时分组" {
					t.Fatal("text/audio snapshot changed", attempts)
				}
			}
		})
	}
}

func TestPostgresAttemptGroupsPersistenceAndFileExecution(t *testing.T) {
	pg := featureDB(t)
	ctx := context.Background()
	if _, err := pg.db.Exec(ctx, "INSERT INTO core_account_groups(id,name)VALUES('snapshot-a','快照分组 A'),('snapshot-b','快照分组 B') ON CONFLICT(id) DO UPDATE SET name=EXCLUDED.name"); err != nil {
		t.Fatal(err)
	}
	accounts := testAccounts(1)
	scoped := context.WithValue(ctx, importScopeKey{}, &accountImportScope{GroupID: "snapshot-a"})
	inserted, err := pg.InsertManagedAccounts(scoped, accounts)
	if err != nil {
		t.Fatal(err)
	}
	if len(inserted) != 1 || inserted[0].GroupName != "快照分组 A" {
		t.Fatal("import lost authoritative name", inserted)
	}
	loaded, err := pg.LoadAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 1 || loaded[0].GroupID != "snapshot-a" || loaded[0].GroupName != "快照分组 A" {
		t.Fatal("startup lost group name", loaded)
	}
	c := testConfig(t)
	c.FileConcurrency = 1
	c.FileQueueSize = 1
	c.FileTimeout = 5 * time.Second
	g := &fileTestGenerator{entered: make(chan struct{}, 2), gate: make(chan struct{})}
	e := NewEngine(c, NewPool(loaded, 1), pg, g)
	defer e.Close()
	defer close(g.gate)
	h := NewHandler(e)
	w := requestJSON(t, h, "POST", "/v1/ppt/generations", "{\"prompt\":\"a presentation\"}", c.APIKey)
	var task exportTask
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &task) != nil {
		t.Fatal("file create", w.Code, w.Body.String())
	}
	select {
	case <-g.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("file generation not entered")
	}
	w = requestJSON(t, h, "PUT", "/admin/account-groups/snapshot-a", "{\"name\":\"分组 A 已改名\",\"revision\":0}", c.AdminKey)
	if w.Code != 200 {
		t.Fatal("rename", w.Code, w.Body.String())
	}
	w = requestJSON(t, h, "POST", "/admin/accounts/move-group", "{\"ids\":[\"a-0\"],\"target_group_id\":\"snapshot-b\"}", c.AdminKey)
	var job adminJob
	if w.Code != 202 || json.Unmarshal(w.Body.Bytes(), &job) != nil {
		t.Fatal("move", w.Code, w.Body.String())
	}
	job = waitImportJob(t, pg, job.ID, 3*time.Second)
	if job.Status != "completed" {
		t.Fatal(job)
	}
	current, _ := e.Pool.Get("a-0")
	if current.GroupID != "snapshot-b" || current.GroupName != "快照分组 B" {
		t.Fatal("runtime move stale", current)
	}
	g.gate <- struct{}{}
	deadline := time.Now().Add(3 * time.Second)
	var detail map[string]any
	for time.Now().Before(deadline) {
		detail, err = pg.ConsoleRequest(ctx, task.ID)
		if err == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err != nil {
		t.Fatal("no file log", err)
	}
	attempts := detail["attempts"].([]Attempt)
	if len(attempts) != 1 || attempts[0].GroupID != "snapshot-a" || attempts[0].GroupName != "快照分组 A" {
		t.Fatal("file history followed current group", attempts)
	}
	// Deleting/renaming a group must not rewrite the already serialized attempt.
	if _, err = pg.db.Exec(ctx, "DELETE FROM core_account_groups WHERE id='snapshot-a'"); err != nil {
		t.Fatal(err)
	}
	detail, err = pg.ConsoleRequest(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail["attempts"].([]Attempt)[0].GroupName != "快照分组 A" {
		t.Fatal("history lost deleted group")
	}
	old := Attempt{AccountID: "legacy-account", Email: "legacy@example.invalid"}
	if err = pg.Log(ctx, "legacy-no-group", Request{N: 1, Model: "gpt-image-2"}, []Attempt{old}, nil, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	detail, err = pg.ConsoleRequest(ctx, "legacy-no-group")
	if err != nil {
		t.Fatal(err)
	}
	if detail["attempts"].([]Attempt)[0].GroupID != "" || detail["attempts"].([]Attempt)[0].GroupName != "" {
		t.Fatal("legacy group was invented")
	}
}
