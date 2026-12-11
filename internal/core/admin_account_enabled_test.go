package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"reflect"
	"testing"
	"time"
)

func TestPoolManualDisableSurvivesInFlight(t *testing.T) {
	account := testAccounts(1)[0]
	pool := NewPool([]Account{account}, 2)
	active, ok := pool.Acquire(nil)
	if !ok {
		t.Fatal("cannot acquire fixture")
	}
	if !pool.SetEnabled(account.ID, false) {
		t.Fatal("cannot disable")
	}
	if _, ok := pool.Acquire(nil); ok {
		t.Fatal("disabled account accepted new work")
	}
	// A successful refresh and generation begun before disable must not reenable.
	updated := pool.UpdateCredentials(active)
	if updated.Enabled {
		t.Fatal("refresh restored disabled state")
	}
	done := pool.Release(active.ID, nil)
	if done.Enabled || done.CallSuccessCount != 1 {
		t.Fatal("in-flight completion was lost or reenabled account")
	}
	if _, ok := pool.Acquire(nil); ok {
		t.Fatal("finished work restored disabled state")
	}
	if !pool.SetEnabled(account.ID, true) {
		t.Fatal("cannot reenable")
	}
	if _, ok := pool.Acquire(nil); !ok {
		t.Fatal("manual enable did not restore scheduling")
	}
	pool.Release(account.ID, nil)
}

func TestPostgresBatchAccountEnabled(t *testing.T) {
	pg, ctx := accountTestDB(t)
	if _, err := pg.db.Exec(ctx, "TRUNCATE core_admin_jobs"); err != nil {
		t.Fatal(err)
	}
	accounts := testAccounts(457)
	for i := range accounts {
		a := &accounts[i]
		a.Email = fmt.Sprintf("enabled-batch-%03d@example.invalid", i)
		a.Route, a.Plan, a.RefreshToken, a.ClientID = "codex", "free", "keep-rt", "keep-client"
		a.CallSuccessCount, a.CallFailureCount = 17, 2
		a.Extra = map[string]json.RawMessage{"large_integer": json.RawMessage("123456789012345678901234567890"), "password": json.RawMessage(`"keep-password"`)}
	}
	accounts[451].Route = "web"
	accounts[452].Plan = "plus"
	accounts[453].Enabled = false
	accounts[454].Email = "not-matched@example.invalid"
	imported, err := pg.InsertManagedAccounts(ctx, accounts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = pg.db.Exec(ctx, "UPDATE core_accounts SET imported_at='2026-12-07T12:00:00Z'"); err != nil {
		t.Fatal(err)
	}
	if _, err = pg.db.Exec(ctx, "UPDATE core_accounts SET imported_at='2026-01-01T00:00:00Z' WHERE id=$1", accounts[455].ID); err != nil {
		t.Fatal(err)
	}
	if _, err = pg.db.Exec(ctx, "INSERT INTO core_account_groups(id,name) VALUES('batch-enable-other','Batch enable other') ON CONFLICT DO NOTHING"); err != nil {
		t.Fatal(err)
	}
	if _, err = pg.db.Exec(ctx, "UPDATE core_accounts SET group_id=$2 WHERE id=$1", accounts[456].ID, "batch-enable-other"); err != nil {
		t.Fatal(err)
	}
	pool := NewPool(imported, 1)
	c := testConfig(t)
	engine := NewEngine(c, pool, pg, nil)
	defer engine.Close()
	handler := NewHandler(engine)
	call := func(payload any) *httptest.ResponseRecorder {
		return requestJSON(t, handler, "POST", "/admin/accounts/enabled", string(compactJSON(payload)), c.AdminKey)
	}
	for _, body := range []string{
		`{}`, `{"all_matching":true}`, `{"ids":[],"enabled":false}`, `{"ids":["a-0"],"all_matching":true,"enabled":false}`,
		`{"ids":["a-0"],"enabled":"false"}`, `{"ids":["a-0"],"enabled":null}`, `{"ids":["a-0"],"enabled":true,"status":"bad"}`,
		`{"ids":["a-0"],"enabled":false,"route":"bad"}`, `{"ids":["a-0"],"enabled":false,"imported_from":"bad"}`,
	} {
		if w := requestJSON(t, handler, "POST", "/admin/accounts/enabled", body, c.AdminKey); w.Code != 400 {
			t.Fatalf("invalid selection accepted: %d %s", w.Code, body)
		}
	}
	for _, key := range []string{"", c.APIKey} {
		if w := requestJSON(t, handler, "POST", "/admin/accounts/enabled", `{"all_matching":true,"enabled":false}`, key); w.Code != 401 {
			t.Fatal("non-admin changed enabled state")
		}
	}
	payload := map[string]any{"all_matching": true, "q": "enabled-batch-", "status": "enabled", "route": "codex", "plan": "free", "group_id": "ungrouped", "imported_from": "2026-12-07", "imported_to": "2026-12-08", "enabled": false}
	engine.accountOps.Lock()
	response := call(payload)
	if response.Code != 202 {
		engine.accountOps.Unlock()
		t.Fatal(response.Code, response.Body.String())
	}
	busy := call(map[string]any{"ids": []string{accounts[0].ID}, "enabled": true})
	engine.accountOps.Unlock()
	if busy.Code != 429 {
		t.Fatal("concurrent enable/disable accepted", busy.Code)
	}
	var job adminJob
	json.Unmarshal(response.Body.Bytes(), &job)
	job = waitImportJob(t, pg, job.ID, 10*time.Second)
	if job.Kind != "disable" || job.Status != "completed" || job.Total != 451 || job.Processed != 451 || job.Succeeded != 451 || job.Failed != 0 {
		t.Fatal("filtered disable missed accounts", job)
	}
	for i, a := range accounts {
		var raw []byte
		var managed *bool
		if err := pg.db.QueryRow(ctx, "SELECT data,managed_enabled FROM core_accounts WHERE id=$1", a.ID).Scan(&raw, &managed); err != nil {
			t.Fatal(err)
		}
		var stored Account
		if err := json.Unmarshal(raw, &stored); err != nil {
			t.Fatal(err)
		}
		expected := a.Enabled && i >= 451
		if stored.Enabled != expected || (i < 451 && (managed == nil || *managed)) {
			t.Fatal("incorrect enabled state", i)
		}
		if stored.Route != a.Route || stored.Plan != a.Plan || stored.RefreshToken != a.RefreshToken || stored.CallSuccessCount != a.CallSuccessCount || !reflect.DeepEqual(stored.Extra, a.Extra) {
			t.Fatal("unrelated fields changed", i)
		}
		live, _ := pool.Get(a.ID)
		if live.Enabled != expected {
			t.Fatal("pool differs from database", i)
		}
	}
	// Even a newer refresh save cannot undo the explicit manual disable.
	stale := accounts[0]
	stale.Revision = time.Now().UnixNano()
	stale.Enabled = true
	if err := pg.SaveAccount(ctx, stale); err != nil {
		t.Fatal(err)
	}
	loaded, err := pg.LoadAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range loaded {
		if a.ID == stale.ID && a.Enabled {
			t.Fatal("refresh restored disabled account on restart")
		}
	}
	jobs, err := pg.ListAccountJobs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range jobs {
		if item.ID == job.ID {
			found = true
		}
	}
	if !found {
		t.Fatal("enable/disable job absent from notifications")
	}
	// Invert status filter: all 451 accounts become enabled, despite membership changing.
	payload["status"], payload["enabled"] = "disabled", true
	response = call(payload)
	if response.Code != 202 {
		t.Fatal(response.Code, response.Body.String())
	}
	json.Unmarshal(response.Body.Bytes(), &job)
	job = waitImportJob(t, pg, job.ID, 10*time.Second)
	if job.Kind != "enable" || job.Succeeded != 452 || job.Failed != 0 {
		t.Fatal("filtered enable missed accounts", job)
	}
	// The one initially disabled account matches this second filter as well.
	var managed *bool
	if err := pg.db.QueryRow(ctx, "SELECT managed_enabled FROM core_accounts WHERE id=$1", accounts[0].ID).Scan(&managed); err != nil || managed != nil {
		t.Fatal("enable failed to clear manual disable", err)
	}
	// Missing/duplicated IDs do not inflate successful changes.
	response = call(map[string]any{"ids": []string{accounts[0].ID, accounts[0].ID, "missing-id"}, "enabled": false})
	if response.Code != 202 {
		t.Fatal(response.Code, response.Body.String())
	}
	json.Unmarshal(response.Body.Bytes(), &job)
	job = waitImportJob(t, pg, job.ID, 5*time.Second)
	if job.Total != 2 || job.Processed != 2 || job.Succeeded != 1 || job.Failed != 1 {
		t.Fatal("invalid ID accounting", job)
	}
}

func TestPostgresEnablePreservesCooldownAndRestart(t *testing.T) {
	pg, ctx := accountTestDB(t)
	account := testAccounts(1)[0]
	zero := float64(0)
	account.Enabled = false
	account.Quota = &zero
	account.AvailableAt = time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
	account.RateLimitedUntil = account.AvailableAt
	if _, err := pg.InsertManagedAccounts(ctx, []Account{account}); err != nil {
		t.Fatal(err)
	}
	pool := NewPool([]Account{account}, 1)
	engine := NewEngine(testConfig(t), pool, pg, nil)
	defer engine.Close()
	api := &API{Engine: engine}
	job := newAdminJob("enable")
	api.runAccountsEnabled(pg, &job, []string{account.ID}, false, consoleQuery{}, true)
	if job.Status != "completed" || job.Succeeded != 1 {
		t.Fatal(job)
	}
	live, _ := pool.Get(account.ID)
	if !live.Enabled || live.Quota == nil || *live.Quota != 0 || !live.AvailableAt.Equal(account.AvailableAt) || !live.RateLimitedUntil.Equal(account.RateLimitedUntil) {
		t.Fatal("enable reset cooldown/quota")
	}
	if _, ok := pool.Acquire(nil); ok {
		t.Fatal("enable bypassed quota/cooldown")
	}
	pending := newAdminJob("disable")
	if err := pg.SaveAdminJob(ctx, pending); err != nil {
		t.Fatal(err)
	}
	if err := pg.RecoverAdminJobs(ctx); err != nil {
		t.Fatal(err)
	}
	recovered, err := pg.GetAdminJob(ctx, pending.ID)
	if err != nil || recovered.Status != "failed" {
		t.Fatal("restart left job running", err)
	}
}

func TestPostgresAccountBatchShutdownPreservesCompleted(t *testing.T) {
	pg, ctx := accountTestDB(t)
	accounts := testAccounts(201)
	if _, err := pg.InsertManagedAccounts(ctx, accounts); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Setenv("TMP", dir)
	t.Setenv("TEMP", dir)
	t.Setenv("TMPDIR", dir)
	engine := NewEngine(testConfig(t), NewPool(accounts, 1), pg, nil)
	defer engine.Close()
	api := &API{Engine: engine}
	job := newAdminJob("disable")
	calls := 0
	api.runAccountBatch(pg, &job, nil, true, consoleQuery{Status: "enabled"}, "停用账号", "完成", func(batchContext context.Context, ids []string) ([]accountBatchChange, error) {
		calls++
		changes, err := pg.setAccountEnabledBatch(batchContext, ids, false)
		if err == nil {
			for _, change := range changes {
				engine.Pool.SetEnabled(change.ID, false)
			}
		}
		engine.cancel()
		return changes, err
	})
	if calls != 1 || job.Status != "failed" || job.Total != 201 || job.Processed != 200 || job.Succeeded != 200 {
		t.Fatal("shutdown did not preserve completed batch", job, calls)
	}
	var disabled int
	if err := pg.db.QueryRow(ctx, "SELECT count(*) FROM core_accounts WHERE managed_enabled=false").Scan(&disabled); err != nil || disabled != 200 {
		t.Fatal("wrong committed count", disabled, err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 0 {
		t.Fatal("selection temp file not cleaned", files, err)
	}
}
