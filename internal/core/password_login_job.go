package core

import (
	"context"
	"errors"
	"net/http"
	"time"
)

type passwordLoginExecutor func(context.Context, *Postgres, string, time.Duration) (string, error)
type passwordLoginRun struct{ wake chan struct{} }
type passwordLoginResult struct {
	id, email string
	err       error
	cancelled bool
}

func safePasswordLoginExecute(execute passwordLoginExecutor, ctx context.Context, pg *Postgres, id string, timeout time.Duration) (email string, err error) {
	defer func() {
		if recover() != nil {
			err = Err(500, "login_internal_error", "账号登录处理异常，本账号未确认完成，可手动重试")
		}
	}()
	return execute(ctx, pg, id, timeout)
}

// 调用方持有 admission.RLock；暂停只保留一个轻量协调协程，不保留登录工作线程。
func (a *API) ensurePasswordLoginRun(pg *Postgres, j adminJob) {
	e := a.Engine
	e.loginRunsMu.Lock()
	defer e.loginRunsMu.Unlock()
	if e.loginRuns == nil {
		e.loginRuns = map[string]*passwordLoginRun{}
	}
	if run := e.loginRuns[j.ID]; run != nil {
		select {
		case run.wake <- struct{}{}:
		default:
		}
		return
	}
	run := &passwordLoginRun{wake: make(chan struct{}, 1)}
	e.loginRuns[j.ID] = run
	e.adminWG.Add(1)
	go func() {
		defer e.adminWG.Done()
		defer func() {
			e.loginRunsMu.Lock()
			delete(e.loginRuns, j.ID)
			e.loginRunsMu.Unlock()
		}()
		a.runPasswordLoginJob(pg, j, run)
	}()
}

func (a *API) runPasswordLoginJob(pg *Postgres, initial adminJob, run *passwordLoginRun) {
	e := a.Engine
	j := initial
	active := map[string]context.CancelFunc{}
	done := make(chan passwordLoginResult, max(1, min(j.Total, j.LoginConcurrency)))
	defer func() {
		for _, stop := range active {
			stop()
		}
		for range len(active) {
			<-done
		}
	}()
	rootDone := e.root.Done()
	shuttingDown := false
	execute := e.loginExecutor
	if execute == nil {
		execute = a.runPasswordLoginContext
	}
	for {
		if e.root.Err() != nil {
			shuttingDown = true
			rootDone = nil
			for _, stop := range active {
				stop()
			}
		}
		if shuttingDown && len(active) == 0 {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if _, err := pg.pausePasswordLoginOnShutdown(ctx, j.ID); err != nil {
				e.Stats.PersistenceErrors.Add(1)
			}
			cancel()
			return
		}
		var retry <-chan time.Time
		if !shuttingDown {
			ctx, cancel := context.WithTimeout(e.root, 5*time.Second)
			current, ids, err := pg.claimPasswordLoginItems(ctx, j.ID)
			cancel()
			if err != nil {
				if e.root.Err() == nil {
					e.Stats.PersistenceErrors.Add(1)
				}
				retry = time.After(time.Second)
			} else {
				j = current
				for _, id := range ids {
					work, stop := context.WithCancel(e.root)
					active[id] = stop
					go func(id string, work context.Context, stop context.CancelFunc, timeout time.Duration) {
						email, err := safePasswordLoginExecute(execute, work, pg, id, timeout)
						cancelled := errors.Is(work.Err(), context.Canceled)
						stop()
						done <- passwordLoginResult{id, email, err, cancelled}
					}(id, work, stop, time.Duration(j.LoginTimeoutSeconds)*time.Second)
				}
				if j.Status == "stopping" || j.Status == "stopped" {
					for _, stop := range active {
						stop()
					}
				}
				if (j.Status == "completed" || j.Status == "stopped" || j.Status == "failed") && len(active) == 0 {
					return
				}
			}
		}
		select {
		case <-rootDone:
			shuttingDown = true
			rootDone = nil
			for _, stop := range active {
				stop()
			}
		case <-run.wake:
		case <-retry:
		case result := <-done:
			delete(active, result.id)
			// 保留结果直到落库确认；数据库故障时不继续分配新的账号。
			for {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				current, err := pg.finishPasswordLoginItem(ctx, j.ID, result.id, result.email, result.err, result.cancelled)
				cancel()
				if err == nil {
					j = current
					break
				}
				e.Stats.PersistenceErrors.Add(1)
				if e.root.Err() != nil {
					return
				}
				time.Sleep(time.Second)
			}
		}
	}
}

func (a *API) controlPasswordLogin(w http.ResponseWriter, r *http.Request) {
	pg, ok := a.loginStore(w)
	if !ok {
		return
	}
	id, action := r.PathValue("id"), r.PathValue("action")
	if action != "pause" && action != "resume" && action != "stop" {
		sendError(w, Err(400, "invalid_job_action", "仅支持暂停、继续或停止任务"))
		return
	}
	e := a.Engine
	e.admission.RLock()
	defer e.admission.RUnlock()
	if e.closing.Load() {
		sendError(w, Err(503, "shutting_down", "服务正在停止"))
		return
	}
	if action == "resume" {
		if err := checkLoginRuntime(); err != nil {
			sendError(w, AsError(err))
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	j, err := pg.controlPasswordLoginJob(ctx, id, action)
	if err != nil {
		if ae, ok := err.(*APIError); ok {
			sendError(w, ae)
		} else {
			managementError(w, err)
		}
		return
	}
	if action == "resume" {
		a.ensurePasswordLoginRun(pg, j)
	} else {
		e.loginRunsMu.Lock()
		if run := e.loginRuns[id]; run != nil {
			select {
			case run.wake <- struct{}{}:
			default:
			}
		}
		e.loginRunsMu.Unlock()
	}
	sendJSON(w, 200, j)
}
