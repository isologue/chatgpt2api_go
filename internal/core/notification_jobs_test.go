package core

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func TestPostgresRunningLoginNotificationPinnedBeforeLimit(t *testing.T) {
	pg := featureDB(t)
	ctx := context.Background()
	if _, err := pg.db.Exec(ctx, "TRUNCATE core_admin_jobs"); err != nil {
		t.Fatal(err)
	}
	defer pg.db.Exec(ctx, "TRUNCATE core_admin_jobs")
	old := time.Now().Add(-2 * time.Hour)
	login := adminJob{ID: "login-notification-old", Kind: "password_login", Status: "running", Total: 1997, Processed: 463, Succeeded: 459, Waiting: 4, Created: old, Updated: time.Now()}
	if err := pg.SaveAdminJob(ctx, login); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.db.Exec(ctx, "UPDATE core_admin_jobs SET created_at=$2 WHERE id=$1", login.ID, old); err != nil {
		t.Fatal(err)
	}
	for i := range 35 {
		created := old.Add(time.Duration(i+1) * time.Minute)
		job := adminJob{ID: fmt.Sprintf("push-notification-%02d", i), Kind: "push", Status: "completed", Total: 1, Processed: 1, Imported: 1, Created: created, Updated: created}
		if err := pg.SaveAdminJob(ctx, job); err != nil {
			t.Fatal(err)
		}
		if _, err := pg.db.Exec(ctx, "UPDATE core_admin_jobs SET created_at=$2 WHERE id=$1", job.ID, created); err != nil {
			t.Fatal(err)
		}
	}
	cleanup := adminJob{ID: "newest-cleanup", Kind: "cleanup_images", Status: "completed", Created: time.Now(), Updated: time.Now()}
	if err := pg.SaveAdminJob(ctx, cleanup); err != nil {
		t.Fatal(err)
	}
	assertPinned := func(accountsOnly bool, expectedProcessed int) {
		t.Helper()
		var jobs []adminJob
		var err error
		if accountsOnly {
			jobs, err = pg.ListAccountJobs(ctx)
		} else {
			jobs, err = pg.ListAdminJobs(ctx)
		}
		if err != nil || len(jobs) != 20 || jobs[0].ID != login.ID || jobs[0].Processed != expectedProcessed {
			t.Fatalf("running login was evicted or not first: accountsOnly=%v jobs=%d err=%v", accountsOnly, len(jobs), err)
		}
		seen := map[string]bool{}
		for _, job := range jobs {
			if seen[job.ID] || (accountsOnly && job.Kind == "cleanup_images") {
				t.Fatal("duplicate or incorrect scope", job.ID)
			}
			seen[job.ID] = true
		}
		if accountsOnly && jobs[1].ID != "push-notification-34" {
			t.Fatal("ordinary notifications no longer newest first", jobs[1])
		}
	}
	for _, accountsOnly := range []bool{false, true} {
		assertPinned(accountsOnly, 463)
	}
	login.Processed, login.Succeeded = 1500, 1496
	login.Updated = time.Now()
	if err := pg.SaveAdminJob(ctx, login); err != nil {
		t.Fatal(err)
	}
	assertPinned(true, 1500)

	e := NewEngine(testConfig(t), NewPool(nil, 1), pg, nil)
	defer e.Close()
	h := NewHandler(e)
	w := requestJSON(t, h, "GET", "/admin/jobs?scope=accounts", "", e.Config.AdminKey)
	var response struct {
		Items []adminJob `json:"items"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil || len(response.Items) != 20 || response.Items[0].ID != login.ID {
		t.Fatal("HTTP notifications dropped active login", w.Code, w.Body.String())
	}
	// 结束后马上解除置顶；等待额外验证的条目不再占用后台任务，也不继续置顶整批。
	for _, status := range []string{"completed", "failed", "interrupted"} {
		login.Status = status
		login.Processed = login.Total
		login.Succeeded = login.Total - login.Waiting
		if err := pg.SaveAdminJob(ctx, login); err != nil {
			t.Fatal(err)
		}
		for _, accountsOnly := range []bool{false, true} {
			var jobs []adminJob
			var err error
			if accountsOnly {
				jobs, err = pg.ListAccountJobs(ctx)
			} else {
				jobs, err = pg.ListAdminJobs(ctx)
			}
			if err != nil || len(jobs) != 20 {
				t.Fatal("finished notification list failed", err)
			}
			for _, job := range jobs {
				if job.ID == login.ID {
					t.Fatal("finished login still pinned ahead of newer notifications", status)
				}
			}
		}
		// 从列表移除不等于删除任务，旧弹窗仍可取得最终结果。
		w = requestJSON(t, h, "GET", "/admin/jobs/"+login.ID, "", e.Config.AdminKey)
		var final adminJob
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &final) != nil || final.Status != status || final.Processed != login.Total {
			t.Fatal("final task detail unavailable", w.Code, w.Body.String())
		}
	}
	// 历史仍在最近范围内的已完成登录，继续按普通时间排序显示，而不是直接隐藏。
	if _, err := pg.db.Exec(ctx, "UPDATE core_admin_jobs SET created_at=now() WHERE id=$1", login.ID); err != nil {
		t.Fatal(err)
	}
	jobs, err := pg.ListAccountJobs(ctx)
	if err != nil || jobs[0].ID != login.ID || jobs[0].Status == "running" {
		t.Fatal("recent finished login was hidden", err)
	}
}
