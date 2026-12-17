package core

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
)

func (s *Postgres) unfinishedPasswordLoginJob(ctx context.Context) (string, error) {
	var id string
	err := s.db.QueryRow(ctx, `SELECT id FROM core_admin_jobs WHERE kind='password_login'
 AND status IN ('running','pausing','paused','stopping') ORDER BY created_at LIMIT 1`).Scan(&id)
	if err == pgx.ErrNoRows {
		return "", nil
	}
	return id, err
}

func (s *Postgres) createPasswordLoginJob(ctx context.Context, j adminJob, ids []string) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(782471902633)"); err != nil {
		return err
	}
	var exists bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM core_admin_jobs WHERE kind='password_login'
 AND status IN ('running','pausing','paused','stopping'))`).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return Err(409, "login_busy", "已有未结束的账密登录任务，请先继续或停止")
	}
	if _, err = tx.Exec(ctx, `INSERT INTO core_admin_jobs(id,kind,status,data) VALUES($1,$2,$3,$4)`, j.ID, j.Kind, j.Status, compactJSON(j)); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO core_login_job_items(job_id,login_id,position,email)
 SELECT $1,i.id,i.position,l.email FROM unnest($2::text[]) WITH ORDINALITY AS i(id,position)
 JOIN core_account_logins l ON l.id=i.id AND l.job_id=$1`, j.ID, ids)
	if err != nil {
		return err
	}
	if int(tag.RowsAffected()) != len(ids) {
		return Err(409, "login_records_changed", "待登录账号发生变化，任务未启动，请重新提交")
	}
	return tx.Commit(ctx)
}

// 所有控制命令和进度写入锁同一任务行。旧工作线程不能覆盖暂停/停止状态。
func (s *Postgres) mutatePasswordLoginJob(ctx context.Context, id string, apply func(pgx.Tx, *adminJob) error) (adminJob, error) {
	var j adminJob
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return j, err
	}
	defer tx.Rollback(ctx)
	var raw []byte
	if err = tx.QueryRow(ctx, "SELECT data FROM core_admin_jobs WHERE id=$1 FOR UPDATE", id).Scan(&raw); err != nil {
		return j, err
	}
	if err = json.Unmarshal(raw, &j); err != nil {
		return j, err
	}
	if j.Kind != "password_login" || !j.LoginControl {
		return j, Err(409, "login_control_unavailable", "该任务不支持暂停与停止；旧版任务请等待完成")
	}
	if err = apply(tx, &j); err != nil {
		return j, err
	}
	j.Updated = time.Now().UTC()
	if _, err = tx.Exec(ctx, "UPDATE core_admin_jobs SET status=$2,data=$3,updated_at=now() WHERE id=$1", id, j.Status, compactJSON(j)); err != nil {
		return j, err
	}
	return j, tx.Commit(ctx)
}

func settlePasswordLoginJob(j *adminJob) {
	if j.Active != 0 {
		return
	}
	now := time.Now().UTC()
	switch {
	case j.Status == "stopping":
		j.Status = "stopped"
		j.StoppedAt = &now
		j.Message = "任务已停止；已入池结果保留，剩余账号已取消，旧任务不能继续"
	case j.Pending == 0 && (j.Status == "running" || j.Status == "pausing"):
		j.Status = "completed"
		j.Message = "本批登录处理完成"
	case j.Status == "pausing":
		j.Status = "paused"
		j.PausedAt = &now
		j.Message = "任务已暂停，点击继续从剩余账号开始"
	}
}

func (s *Postgres) controlPasswordLoginJob(ctx context.Context, id, action string) (adminJob, error) {
	return s.mutatePasswordLoginJob(ctx, id, func(tx pgx.Tx, j *adminJob) error {
		switch action {
		case "pause":
			if j.Status == "paused" || j.Status == "pausing" {
				return nil
			}
			if j.Status != "running" {
				return Err(409, "invalid_job_state", "当前任务不能暂停")
			}
			j.Status = "pausing"
			j.Message = "停止分配新账号，等待正在执行的账号安全收尾"
		case "resume":
			if j.Status == "running" {
				return nil
			}
			if j.Status != "paused" {
				return Err(409, "invalid_job_state", "只有已暂停任务可以继续；已停止任务请重新创建")
			}
			j.Status = "running"
			j.Message = "已继续，保留原进度、线路及并发配置"
		case "stop":
			if j.Status == "stopped" {
				return nil
			}
			if j.Status != "running" && j.Status != "pausing" && j.Status != "paused" && j.Status != "stopping" {
				return Err(409, "invalid_job_state", "当前任务已结束，不能停止")
			}
			j.Status = "stopping"
			j.Message = "正在停止任务；已取得凭据的账号会先安全保存"
			tag, err := tx.Exec(ctx, "UPDATE core_login_job_items SET status='cancelled',message='任务已停止，未执行' WHERE job_id=$1 AND status='pending'", id)
			if err != nil {
				return err
			}
			j.Cancelled += int(tag.RowsAffected())
			j.Pending -= int(tag.RowsAffected())
			if _, err = tx.Exec(ctx, `UPDATE core_account_logins l SET status='cancelled',stage='',error_code='login_cancelled',
 message='所属任务已停止，账号未执行；可新建任务',updated_at=now() WHERE job_id=$1
 AND EXISTS(SELECT 1 FROM core_login_job_items i WHERE i.job_id=$1 AND i.login_id=l.id AND i.status='cancelled')`, id); err != nil {
				return err
			}
		default:
			return Err(400, "invalid_job_action", "仅支持 pause、resume 或 stop")
		}
		settlePasswordLoginJob(j)
		return nil
	})
}

func (s *Postgres) claimPasswordLoginItems(ctx context.Context, id string) (adminJob, []string, error) {
	ids := []string{}
	j, err := s.mutatePasswordLoginJob(ctx, id, func(tx pgx.Tx, j *adminJob) error {
		if j.Status != "running" {
			return nil
		}
		limit := min(j.LoginConcurrency-j.Active, j.Pending)
		if limit <= 0 {
			settlePasswordLoginJob(j)
			return nil
		}
		rows, err := tx.Query(ctx, `WITH pending AS (
 SELECT login_id FROM core_login_job_items WHERE job_id=$1 AND status='pending' ORDER BY position LIMIT $2)
 UPDATE core_login_job_items i SET status='running',message='' FROM pending p
 WHERE i.job_id=$1 AND i.login_id=p.login_id RETURNING i.login_id`, id, limit)
		if err != nil {
			return err
		}
		for rows.Next() {
			var item string
			if err = rows.Scan(&item); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, item)
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return err
		}
		j.Active += len(ids)
		j.Pending -= len(ids)
		return nil
	})
	return j, ids, err
}

func (s *Postgres) finishPasswordLoginItem(ctx context.Context, jobID, id, email string, result error, cancelled bool) (adminJob, error) {
	return s.mutatePasswordLoginJob(ctx, jobID, func(tx pgx.Tx, j *adminJob) error {
		status, message := "succeeded", ""
		if result != nil {
			message = AsError(result).Message
			switch {
			case cancelled:
				if j.Status == "stopping" || j.Status == "stopped" {
					status = "cancelled"
					message = "任务停止，已取消"
				} else {
					status = "pending"
					message = "服务中断，等待手动继续"
				}
			case loginWaiting(result):
				status = "waiting_verification"
			default:
				status = "failed"
			}
		}
		tag, err := tx.Exec(ctx, "UPDATE core_login_job_items SET status=$3,message=$4,email=CASE WHEN $5='' THEN email ELSE $5 END WHERE job_id=$1 AND login_id=$2 AND status='running'", jobID, id, status, message, email)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		j.Active--
		switch status {
		case "succeeded":
			j.Processed++
			j.Succeeded++
		case "waiting_verification":
			j.Processed++
			j.Waiting++
		case "failed":
			j.Processed++
			j.Failed++
		case "pending":
			j.Pending++
		case "cancelled":
			j.Cancelled++
		}
		if (status == "failed" || status == "waiting_verification") && len(j.Errors) < 100 {
			j.Errors = append(j.Errors, adminJobError{Kind: status, AccountID: id, Email: email, Message: message})
		}
		if status == "pending" || status == "cancelled" {
			if _, err = tx.Exec(ctx, `UPDATE core_account_logins SET status=CASE WHEN $3='pending' AND tokens IS NOT NULL THEN 'credentials_ready' ELSE $3 END,
 stage='',error_code=CASE WHEN $3='cancelled' THEN 'login_cancelled' ELSE 'login_interrupted' END,message=$4,updated_at=now() WHERE id=$1 AND job_id=$2`, id, jobID, status, message); err != nil {
				return err
			}
		} else {
			code := ""
			if result != nil {
				code = AsError(result).Code
			}
			if _, err = tx.Exec(ctx, `UPDATE core_account_logins SET status=$3,stage='',error_code=$4,message=$5,updated_at=now()
 WHERE id=$1 AND job_id=$2`, id, jobID, status, code, message); err != nil {
				return err
			}
		}
		settlePasswordLoginJob(j)
		return nil
	})
}

func (s *Postgres) pausePasswordLoginOnShutdown(ctx context.Context, id string) (adminJob, error) {
	return s.mutatePasswordLoginJob(ctx, id, func(_ pgx.Tx, j *adminJob) error {
		if j.Status == "running" || j.Status == "pausing" {
			j.Status = "paused"
			now := time.Now().UTC()
			j.PausedAt = &now
			j.Message = "服务停止，任务已暂停；请手动继续，已完成账号不重跑"
		}
		settlePasswordLoginJob(j)
		return nil
	})
}

func (s *Postgres) loginRecordInOpenJob(ctx context.Context, id string) (bool, error) {
	var exists bool
	err := s.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM core_login_job_items i JOIN core_admin_jobs j ON j.id=i.job_id
 WHERE i.login_id=$1 AND j.kind='password_login' AND j.status IN ('running','pausing','paused','stopping'))`, id).Scan(&exists)
	return exists, err
}

// 重启仅重建进度，不启动登录。一次按任务聚合，不在每个账号完成时扫描整个批次。
func (s *Postgres) recoverControlledPasswordLoginJobs(ctx context.Context) error {
	rows, err := s.db.Query(ctx, `SELECT id FROM core_admin_jobs WHERE kind='password_login'
 AND data->>'login_control'='true' AND status IN ('running','pausing','paused','stopping')`)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		_, err = s.mutatePasswordLoginJob(ctx, id, func(tx pgx.Tx, j *adminJob) error {
			if _, err := tx.Exec(ctx, `UPDATE core_login_job_items i SET
 status=CASE WHEN l.status IN ('succeeded','failed','waiting_verification') THEN l.status ELSE 'pending' END,
 message=CASE WHEN l.status IN ('failed','waiting_verification') THEN l.message ELSE '' END
 FROM core_account_logins l WHERE i.job_id=$1 AND i.status='running' AND l.id=i.login_id AND l.job_id=$1`, id); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "UPDATE core_login_job_items SET status='pending' WHERE job_id=$1 AND status='running'", id); err != nil {
				return err
			}
			if j.Status == "stopping" {
				if _, err := tx.Exec(ctx, "UPDATE core_login_job_items SET status='cancelled',message='任务停止，未执行' WHERE job_id=$1 AND status='pending'", id); err != nil {
					return err
				}
			}
			if err := tx.QueryRow(ctx, `SELECT count(*) FILTER(WHERE status='succeeded'),count(*) FILTER(WHERE status='failed'),
 count(*) FILTER(WHERE status='waiting_verification'),count(*) FILTER(WHERE status='pending'),count(*) FILTER(WHERE status='cancelled')
 FROM core_login_job_items WHERE job_id=$1`, id).Scan(&j.Succeeded, &j.Failed, &j.Waiting, &j.Pending, &j.Cancelled); err != nil {
				return err
			}
			j.Active = 0
			j.Processed = j.Succeeded + j.Failed + j.Waiting
			j.Errors = []adminJobError{}
			errs, err := tx.Query(ctx, "SELECT login_id,email,status,message FROM core_login_job_items WHERE job_id=$1 AND status IN ('failed','waiting_verification') ORDER BY position LIMIT 100", id)
			if err != nil {
				return err
			}
			for errs.Next() {
				var item adminJobError
				if err = errs.Scan(&item.AccountID, &item.Email, &item.Kind, &item.Message); err != nil {
					errs.Close()
					return err
				}
				j.Errors = append(j.Errors, item)
			}
			errs.Close()
			if err = errs.Err(); err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, `UPDATE core_account_logins l SET status=CASE WHEN i.status='cancelled' THEN 'cancelled' WHEN l.tokens IS NOT NULL THEN 'credentials_ready' ELSE 'pending' END,
 stage='',message='服务重启，任务等待手动继续或已取消',updated_at=now() FROM core_login_job_items i
 WHERE i.job_id=$1 AND l.job_id=$1 AND i.login_id=l.id AND i.status IN ('pending','cancelled')`, id); err != nil {
				return err
			}
			if j.Status != "paused" {
				j.Status = map[bool]string{true: "stopping", false: "pausing"}[j.Status == "stopping"]
			}
			settlePasswordLoginJob(j)
			if j.Status == "paused" {
				j.Message = "服务重启，任务保持暂停；请手动继续，已完成账号不重跑"
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}
