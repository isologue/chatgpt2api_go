package core

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

func TestPoolRoutingPatchPreservesFieldsAndStaleRefresh(t *testing.T) {
	a := testAccounts(1)[0]
	a.Route = "codex"
	a.Plan = "plus"
	a.RefreshToken = "private-rt"
	a.Revision = 1
	p := NewPool([]Account{a}, 1)
	route := "web"
	changed := p.updateRoutingFields(a.ID, &route, nil, time.Now().UnixNano())
	if changed.Route != "web" || changed.Plan != "plus" || changed.RefreshToken != a.RefreshToken {
		t.Fatal("patch changed unselected fields")
	}
	stale := a
	stale.Quota = new(float64)
	*stale.Quota = 3
	updated := p.UpdateCredentials(stale)
	if updated.Route != "web" || updated.Plan != "plus" || updated.Quota == nil || *updated.Quota != 3 {
		t.Fatal("old refresh undid routing edit or lost new quota")
	}
	plan := "pro"
	changed = p.updateRoutingFields(a.ID, nil, &plan, 0)
	if changed.Plan != "pro" || changed.Route != "web" {
		t.Fatal("plan-only patch changed route")
	}
	fresh := changed
	fresh.Plan = "team"
	updated = p.UpdateCredentials(fresh)
	if updated.Plan != "team" {
		t.Fatal("new remote metadata cannot update plan")
	}
}

func TestPostgresBatchAccountRouting(t *testing.T) {
	pg, ctx := accountTestDB(t)
	if _, err := pg.db.Exec(ctx, "TRUNCATE core_admin_jobs"); err != nil {
		t.Fatal(err)
	}
	c := testConfig(t)
	accounts := testAccounts(454)
	for i := range accounts {
		a := &accounts[i]
		a.Email = fmt.Sprintf("batch-%03d@example.invalid", i)
		a.Route = "codex"
		a.Plan = "free"
		a.RefreshToken = "private-rt"
		a.ClientID = "keep-client"
		a.Score = 72
		a.Extra = map[string]json.RawMessage{"large_integer": json.RawMessage("123456789012345678901234567890"), "password": json.RawMessage(`"private-password"`)}
	}
	accounts[451].Route = "web"
	accounts[452].Plan = "plus"
	accounts[453].Enabled = false
	inserted, err := pg.InsertManagedAccounts(ctx, accounts)
	if err != nil || len(inserted) != len(accounts) {
		t.Fatal("fixture import", err)
	}
	pool := NewPool(inserted, 1)
	e := NewEngine(c, pool, pg, nil)
	defer e.Close()
	h := NewHandler(e)
	call := func(payload any) *httptest.ResponseRecorder {
		return requestJSON(t, h, "POST", "/admin/accounts/routing", string(compactJSON(payload)), c.AdminKey)
	}
	for _, bad := range []map[string]any{
		{"target_route": "web"},
		{"ids": []string{accounts[0].ID}},
		{"all_matching": true, "ids": []string{accounts[0].ID}, "target_plan": "plus"},
		{"all_matching": true, "target_route": "invalid"},
		{"all_matching": true, "target_plan": "invalid"},
		{"all_matching": true, "target_route": "web", "imported_from": "bad-date"},
		{"all_matching": true, "target_route": "web", "route": "invalid"},
	} {
		if w := call(bad); w.Code != 400 {
			t.Fatalf("invalid input accepted %d", w.Code)
		}
	}
	for _, key := range []string{"", c.APIKey} {
		if w := requestJSON(t, h, "POST", "/admin/accounts/routing", `{"all_matching":true,"target_route":"web"}`, key); w.Code != 401 {
			t.Fatal("non-admin changed labels")
		}
	}
	// Hold the first batch so the second submission deterministically sees busy.
	e.accountOps.Lock()
	w := call(map[string]any{"all_matching": true, "route": "codex", "plan": "free", "status": "enabled", "q": "batch-", "target_route": "web", "target_plan": "pro"})
	if w.Code != 202 {
		e.accountOps.Unlock()
		t.Fatal(w.Code, w.Body.String())
	}
	busy := call(map[string]any{"ids": []string{accounts[0].ID}, "target_plan": "plus"})
	e.accountOps.Unlock()
	if busy.Code != 429 {
		t.Fatal("concurrent routing batch accepted", busy.Code)
	}
	var job adminJob
	json.Unmarshal(w.Body.Bytes(), &job)
	job = waitImportJob(t, pg, job.ID, 10*time.Second)
	if job.Status != "completed" || job.Total != 451 || job.Processed != 451 || job.Succeeded != 451 || job.Failed != 0 {
		t.Fatal("filtered route change skipped accounts", job)
	}
	for i, a := range accounts {
		var raw []byte
		if err = pg.db.QueryRow(ctx, "SELECT data FROM core_accounts WHERE id=$1", a.ID).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var stored Account
		json.Unmarshal(raw, &stored)
		expectedRoute, expectedPlan := a.Route, a.Plan
		if i < 451 {
			expectedRoute, expectedPlan = "web", "pro"
		}
		if stored.Route != expectedRoute || stored.Plan != expectedPlan || stored.ClientID != "keep-client" || stored.RefreshToken != "private-rt" || stored.Score != 72 || string(stored.Extra["large_integer"]) != "123456789012345678901234567890" {
			t.Fatal("batch changed unselected fields or excluded account", i)
		}
		inPool, _ := pool.Get(a.ID)
		if inPool.Route != expectedRoute || inPool.Plan != expectedPlan {
			t.Fatal("memory labels differ", i)
		}
	}
	jobs, err := pg.ListAccountJobs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, j := range jobs {
		if j.ID == job.ID {
			found = true
		}
	}
	if !found {
		t.Fatal("routing job missing from notifications")
	}
	// Missing and duplicated IDs; plan-only changes never blank out route.
	w = call(map[string]any{"ids": []string{accounts[0].ID, accounts[0].ID, "missing-id"}, "target_plan": "plus"})
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	json.Unmarshal(w.Body.Bytes(), &job)
	job = waitImportJob(t, pg, job.ID, 5*time.Second)
	if job.Total != 2 || job.Processed != 2 || job.Succeeded != 1 || job.Failed != 1 {
		t.Fatal("ID selection accounting wrong", job)
	}
	got, _ := pool.Get(accounts[0].ID)
	if got.Route != "web" || got.Plan != "plus" {
		t.Fatal("plan-only batch changed route")
	}
	// Single-account PATCH also preserves unknown large numbers.
	w = requestJSON(t, h, "PATCH", "/admin/accounts/"+accounts[0].ID, `{"route":"codex"}`, c.AdminKey)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var integer string
	if err = pg.db.QueryRow(ctx, "SELECT data->>'large_integer' FROM core_accounts WHERE id=$1", accounts[0].ID).Scan(&integer); err != nil || integer != "123456789012345678901234567890" {
		t.Fatal("single routing edit lost numeric precision", err)
	}
}

func TestPostgresRoutingSnapshotIsStable(t *testing.T) {
	pg, ctx := accountTestDB(t)
	accounts := testAccounts(2)
	for i := range accounts {
		accounts[i].Route = "codex"
	}
	if _, err := pg.InsertManagedAccounts(ctx, accounts); err != nil {
		t.Fatal(err)
	}
	file, total, err := pg.snapshotAccountSelection(ctx, consoleQuery{Route: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { file.Close(); os.Remove(file.Name()) }()
	if total != 2 {
		t.Fatal("snapshot count wrong")
	}
	route := "web"
	if _, err := pg.setAccountRoutingBatch(ctx, []string{accounts[0].ID}, &route, nil); err != nil {
		t.Fatal(err)
	}
	added := testAccounts(1)[0]
	added.ID = "after-snapshot"
	added.AccessToken = "after-snapshot-token"
	added.Route = "codex"
	if _, err := pg.InsertManagedAccounts(ctx, []Account{added}); err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(file)
	ids := map[string]bool{}
	for {
		var id string
		err := dec.Decode(&id)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		ids[id] = true
	}
	if len(ids) != 2 || !ids[accounts[0].ID] || !ids[accounts[1].ID] || ids[added.ID] {
		t.Fatal("snapshot membership changed")
	}
	// Cancelled selection does not need a long-lived task or leak a connection.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if f, _, err := pg.snapshotAccountSelection(cancelled, consoleQuery{}); err == nil {
		f.Close()
		os.Remove(f.Name())
		t.Fatal("cancelled snapshot succeeded")
	}
}
