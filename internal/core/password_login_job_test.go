package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"
)

type loginControlRig struct {
	e  *Engine
	pg *Postgres
	h  http.Handler
	c  Config
}

func newLoginControlRig(t *testing.T, execute passwordLoginExecutor) *loginControlRig {
	t.Helper()
	pg, ctx := accountTestDB(t)
	if _, err := pg.db.Exec(ctx, "TRUNCATE core_login_job_items,core_account_logins,core_admin_jobs"); err != nil {
		t.Fatal(err)
	}
	c := testConfig(t)
	pool := NewPool(nil, 1)
	native, err := NewNative(c, pool, pg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(native.Close)
	e := NewEngine(c, pool, pg, native)
	e.loginExecutor = execute
	t.Cleanup(e.Close)
	return &loginControlRig{e, pg, NewHandler(e), c}
}
func (r *loginControlRig) start(t *testing.T, n int) adminJob {
	t.Helper()
	accounts := make([]passwordLoginInput, n)
	for i := range accounts {
		accounts[i] = passwordLoginInput{Email: fmt.Sprintf("control-%d@example.invalid", i), Password: "fixture-password", Route: "web", GroupID: "ungrouped"}
	}
	w := requestJSON(t, r.h, "POST", "/admin/accounts/password-login", string(compactJSON(map[string]any{"accounts": accounts, "concurrency": 3, "timeout_seconds": 180})), r.c.AdminKey)
	if w.Code != 202 {
		t.Fatalf("start: %d %s", w.Code, w.Body.String())
	}
	var j adminJob
	json.Unmarshal(w.Body.Bytes(), &j)
	return j
}
func (r *loginControlRig) control(t *testing.T, id, action string, code int) adminJob {
	t.Helper()
	w := requestJSON(t, r.h, "POST", "/admin/jobs/"+id+"/"+action, "{}", r.c.AdminKey)
	if w.Code != code {
		t.Fatalf("%s: %d %s", action, w.Code, w.Body.String())
	}
	var j adminJob
	if code == 200 {
		json.Unmarshal(w.Body.Bytes(), &j)
	}
	return j
}
func waitLoginControl(t *testing.T, pg *Postgres, id string, ready func(adminJob) bool) adminJob {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var j adminJob
	for time.Now().Before(deadline) {
		var err error
		j, err = pg.GetAdminJob(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if ready(j) {
			return j
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("login task did not reach expected state: %+v", j)
	return j
}
func receiveLoginStarts(t *testing.T, started <-chan string, n int) {
	t.Helper()
	for range n {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("login workers did not start")
		}
	}
}
func waitLoginIdle(t *testing.T, e *Engine) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for e.loginBusy.Load() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if e.loginBusy.Load() {
		t.Fatal("finished task did not release login batch")
	}
}

func TestPostgresPasswordLoginPauseResumeStop(t *testing.T) {
	started := make(chan string, 30)
	release := make(chan struct{}, 30)
	r := newLoginControlRig(t, func(ctx context.Context, _ *Postgres, id string, _ time.Duration) (string, error) {
		started <- id
		select {
		case <-release:
			return "fixture@example.invalid", nil
		case <-ctx.Done():
			return "fixture@example.invalid", ctx.Err()
		}
	})
	j := r.start(t, 9)
	receiveLoginStarts(t, started, 3)
	for _, action := range []string{"pause", "resume", "stop"} {
		if w := requestJSON(t, r.h, "POST", "/admin/jobs/"+j.ID+"/"+action, "{}", r.c.APIKey); w.Code != 401 {
			t.Fatal("caller key controlled admin job")
		}
	}
	paused := r.control(t, j.ID, "pause", 200)
	if paused.Status != "pausing" || paused.Active != 3 || paused.Pending != 6 {
		t.Fatal(paused)
	}
	r.control(t, j.ID, "pause", 200)
	for range 3 {
		release <- struct{}{}
	}
	paused = waitLoginControl(t, r.pg, j.ID, func(j adminJob) bool { return j.Status == "paused" })
	if paused.Processed != 3 || paused.Succeeded != 3 || paused.Active != 0 || paused.Pending != 6 || paused.PausedAt == nil {
		t.Fatal(paused)
	}
	select {
	case <-started:
		t.Fatal("paused task dispatched new login")
	case <-time.After(40 * time.Millisecond):
	}
	if w := requestJSON(t, r.h, "POST", "/admin/accounts/password-login", `{"accounts":[{"email":"new@example.invalid","password":"fixture"}]}`, r.c.AdminKey); w.Code != 409 {
		t.Fatal("paused task allowed a second batch", w.Code)
	}
	jobs, err := r.pg.ListAccountJobs(context.Background())
	if err != nil || len(jobs) == 0 || jobs[0].ID != j.ID {
		t.Fatal("paused task lost from notifications", err)
	}
	r.control(t, j.ID, "resume", 200)
	r.control(t, j.ID, "resume", 200)
	receiveLoginStarts(t, started, 3)
	select {
	case <-started:
		t.Fatal("duplicate resume exceeded concurrency")
	case <-time.After(30 * time.Millisecond):
	}
	r.control(t, j.ID, "stop", 200)
	stopped := waitLoginControl(t, r.pg, j.ID, func(j adminJob) bool { return j.Status == "stopped" })
	if stopped.Processed != 3 || stopped.Cancelled != 6 || stopped.Failed != 0 || stopped.Active != 0 || stopped.Pending != 0 || stopped.StoppedAt == nil {
		t.Fatal("cancel counted as failure or progress lost", stopped)
	}
	r.control(t, j.ID, "stop", 200)
	r.control(t, j.ID, "resume", 409)
	r.control(t, j.ID, "pause", 409)
	waitLoginIdle(t, r.e)
	next := r.start(t, 1)
	receiveLoginStarts(t, started, 1)
	release <- struct{}{}
	finished := waitLoginControl(t, r.pg, next.ID, func(j adminJob) bool { return j.Status == "completed" })
	if finished.Processed != 1 || finished.Succeeded != 1 || next.ID == j.ID {
		t.Fatal("new batch was not independent", finished)
	}
}

func TestPostgresPasswordLoginShutdownAndRestart(t *testing.T) {
	started := make(chan string, 20)
	release := make(chan struct{}, 20)
	execute := func(ctx context.Context, _ *Postgres, id string, _ time.Duration) (string, error) {
		started <- id
		select {
		case <-release:
			return "fixture@example.invalid", nil
		case <-ctx.Done():
			return "fixture@example.invalid", ctx.Err()
		}
	}
	r := newLoginControlRig(t, execute)
	j := r.start(t, 6)
	receiveLoginStarts(t, started, 3)
	release <- struct{}{}
	receiveLoginStarts(t, started, 1)
	r.e.Close()
	paused, err := r.pg.GetAdminJob(context.Background(), j.ID)
	if err != nil || paused.Status != "paused" || paused.Succeeded != 1 || paused.Pending != 5 || paused.Active != 0 || paused.Failed != 0 || paused.LoginConcurrency != 3 || paused.LoginTimeoutSeconds != 180 {
		t.Fatal("shutdown did not preserve progress", paused, err)
	}
	if err = r.pg.RecoverAdminJobs(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Rebuild the engine, not the task, to verify no implicit login starts.
	native, err := NewNative(r.c, NewPool(nil, 1), r.pg)
	if err != nil {
		t.Fatal(err)
	}
	defer native.Close()
	e := NewEngine(r.c, NewPool(nil, 1), r.pg, native)
	e.loginExecutor = execute
	defer e.Close()
	r.e = e
	r.h = NewHandler(e)
	select {
	case <-started:
		t.Fatal("restart automatically resumed login")
	case <-time.After(30 * time.Millisecond):
	}
	if w := requestJSON(t, r.h, "POST", "/admin/accounts/password-login", `{"accounts":[{"email":"other@example.invalid","password":"fixture"}]}`, r.c.AdminKey); w.Code != 409 {
		t.Fatal("restart lost paused batch guard", w.Code)
	}
	var itemID string
	if err = r.pg.db.QueryRow(context.Background(), "SELECT login_id FROM core_login_job_items WHERE job_id=$1 AND status='pending' LIMIT 1", j.ID).Scan(&itemID); err != nil {
		t.Fatal(err)
	}
	if w := requestJSON(t, r.h, "DELETE", "/admin/accounts/password-login/"+itemID, "", r.c.AdminKey); w.Code != 409 {
		t.Fatal("deleted record belonging to paused batch", w.Code)
	}
	r.control(t, j.ID, "resume", 200)
	receiveLoginStarts(t, started, 3)
	for range 3 {
		release <- struct{}{}
	}
	receiveLoginStarts(t, started, 2)
	for range 2 {
		release <- struct{}{}
	}
	complete := waitLoginControl(t, r.pg, j.ID, func(j adminJob) bool { return j.Status == "completed" })
	if complete.Succeeded != 6 || complete.Processed != 6 || complete.Failed != 0 {
		t.Fatal("restart reran completed records", complete)
	}
	if err = r.pg.RecoverAdminJobs(context.Background()); err != nil {
		t.Fatal(err)
	}
	after, _ := r.pg.GetAdminJob(context.Background(), j.ID)
	if after.Status != "completed" {
		t.Fatal("restart changed terminal job")
	}
}

func TestPostgresPasswordLoginStopPreservesSavingResult(t *testing.T) {
	started := make(chan string, 6)
	finishSave := make(chan struct{})
	saved := make(chan struct{}, 1)
	r := newLoginControlRig(t, func(ctx context.Context, pg *Postgres, id string, _ time.Duration) (string, error) {
		var position int
		pg.db.QueryRow(context.Background(), "SELECT position FROM core_login_job_items WHERE login_id=$1 ORDER BY job_id LIMIT 1", id).Scan(&position)
		started <- id
		if position == 1 {
			close(saved)
			<-finishSave
			return "saved@example.invalid", nil
		}
		<-ctx.Done()
		return "cancelled@example.invalid", ctx.Err()
	})
	defer func() {
		select {
		case <-finishSave:
		default:
			close(finishSave)
		}
	}()
	j := r.start(t, 5)
	receiveLoginStarts(t, started, 3)
	<-saved
	r.control(t, j.ID, "stop", 200)
	close(finishSave)
	stopped := waitLoginControl(t, r.pg, j.ID, func(j adminJob) bool { return j.Status == "stopped" })
	if stopped.Succeeded != 1 || stopped.Processed != 1 || stopped.Cancelled != 4 || stopped.Failed != 0 {
		t.Fatal("safe save was discarded during stop", stopped)
	}
	if err := r.pg.RecoverAdminJobs(context.Background()); err != nil {
		t.Fatal(err)
	}
	after, _ := r.pg.GetAdminJob(context.Background(), j.ID)
	if after.Status != "stopped" {
		t.Fatal("stopped task resurrected")
	}
}

func TestPostgresPasswordLoginRecoverInterruptedItem(t *testing.T) {
	r := newLoginControlRig(t, nil)
	ctx := context.Background()
	j := newAdminJob("password_login")
	j.LoginControl = true
	j.LoginConcurrency = 3
	j.LoginTimeoutSeconds = 180
	j.Total = 3
	j.Pending = 3
	var ids []string
	for i := range 3 {
		id, err := r.pg.saveLoginInput(ctx, passwordLoginInput{Email: fmt.Sprintf("recover-%d@example.invalid", i), Password: "fixture", Route: "web", GroupID: "ungrouped"})
		if err != nil {
			t.Fatal(err)
		}
		r.pg.db.Exec(ctx, "UPDATE core_account_logins SET job_id=$2 WHERE id=$1", id, j.ID)
		ids = append(ids, id)
	}
	if err := r.pg.createPasswordLoginJob(ctx, j, ids); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.pg.claimPasswordLoginItems(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	r.pg.db.Exec(ctx, "UPDATE core_account_logins SET status='succeeded' WHERE id=$1", ids[0])
	r.pg.db.Exec(ctx, "UPDATE core_account_logins SET status='credentials_ready',tokens=$2 WHERE id=$1", ids[1], []byte(`{"access_token":"fixture-at","refresh_token":"fixture-rt"}`))
	r.pg.db.Exec(ctx, "UPDATE core_account_logins SET status='waiting_verification',message='需要额外验证' WHERE id=$1", ids[2])
	if err := r.pg.RecoverAdminJobs(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := r.pg.GetAdminJob(ctx, j.ID)
	if got.Status != "paused" || got.Succeeded != 1 || got.Waiting != 1 || got.Processed != 2 || got.Pending != 1 || got.Active != 0 || len(got.Errors) != 1 {
		t.Fatal("crash recovery failed", got)
	}
	_, tokens, err := r.pg.loadLoginInput(ctx, ids[1])
	if err != nil || len(tokens) == 0 {
		t.Fatal("restart discarded acquired credentials")
	}
	if _, err = r.pg.controlPasswordLoginJob(ctx, j.ID, "resume"); err != nil {
		t.Fatal(err)
	}
	if _, _, err = r.pg.claimPasswordLoginItems(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = r.pg.controlPasswordLoginJob(ctx, j.ID, "stop"); err != nil {
		t.Fatal(err)
	}
	if err = r.pg.RecoverAdminJobs(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ = r.pg.GetAdminJob(ctx, j.ID)
	if got.Status != "stopped" || got.Cancelled != 1 {
		t.Fatal(got)
	}
}
