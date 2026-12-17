package core

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const accountLoginSchema = `
CREATE TABLE IF NOT EXISTS core_account_logins(
 id text PRIMARY KEY,email text NOT NULL,route text NOT NULL DEFAULT 'codex',group_id text NOT NULL,
 credentials jsonb NOT NULL,status text NOT NULL DEFAULT 'pending',stage text NOT NULL DEFAULT '',
 error_code text NOT NULL DEFAULT '',message text NOT NULL DEFAULT '',account_id text NOT NULL DEFAULT '',
 job_id text NOT NULL DEFAULT '',tokens jsonb,created_at timestamptz NOT NULL DEFAULT now(),updated_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE(email,route));
CREATE TABLE IF NOT EXISTS core_login_job_items(
 job_id text NOT NULL,login_id text NOT NULL,position bigint NOT NULL,
 status text NOT NULL DEFAULT 'pending',email text NOT NULL DEFAULT '',message text NOT NULL DEFAULT '',
 PRIMARY KEY(job_id,login_id));
CREATE INDEX IF NOT EXISTS core_login_job_items_pending ON core_login_job_items(job_id,status,position);
CREATE INDEX IF NOT EXISTS core_login_job_items_login ON core_login_job_items(login_id,job_id);
CREATE INDEX IF NOT EXISTS core_admin_jobs_open_login ON core_admin_jobs(created_at DESC,id DESC)
 WHERE kind='password_login' AND status IN ('running','pausing','paused','stopping');

`

type accountLoginRecord struct {
	ID        string    `json:"id"`
	Email     string    `json:"email"`
	Route     string    `json:"route"`
	GroupID   string    `json:"group_id"`
	Status    string    `json:"status"`
	Stage     string    `json:"stage"`
	ErrorCode string    `json:"error_code,omitempty"`
	Message   string    `json:"message,omitempty"`
	AccountID string    `json:"account_id,omitempty"`
	JobID     string    `json:"job_id,omitempty"`
	HasTOTP   bool      `json:"has_totp"`
	Updated   time.Time `json:"updated_at"`
}

func (s *Postgres) saveLoginInput(ctx context.Context, in passwordLoginInput) (string, error) {
	loginID, err := uuid.NewV7()
	if err != nil {
		return "", err
	}
	var id string
	err = s.db.QueryRow(ctx, `INSERT INTO core_account_logins(id,email,route,group_id,credentials) VALUES($1,$2,$3,$4,$5)
 ON CONFLICT(email,route) DO UPDATE SET credentials=excluded.credentials,group_id=excluded.group_id,
 tokens=CASE WHEN core_account_logins.status='succeeded' THEN NULL ELSE core_account_logins.tokens END,
 status=CASE WHEN core_account_logins.tokens IS NOT NULL AND core_account_logins.status<>'succeeded' THEN 'credentials_ready' ELSE 'pending' END,
 stage='',message='',error_code='',updated_at=now() RETURNING id`, "login_"+loginID.String(), in.Email, in.Route, in.GroupID, compactJSON(in)).Scan(&id)
	return id, err
}
func (s *Postgres) loadLoginInput(ctx context.Context, id string) (passwordLoginInput, json.RawMessage, error) {
	var in passwordLoginInput
	var raw, tokens []byte
	err := s.db.QueryRow(ctx, "SELECT credentials,tokens FROM core_account_logins WHERE id=$1", id).Scan(&raw, &tokens)
	if err != nil {
		return in, nil, err
	}
	err = json.Unmarshal(raw, &in)
	return in, tokens, err
}
func (s *Postgres) loginRecords(ctx context.Context, before string, limit int) ([]accountLoginRecord, error) {
	// UUID cursors use a stable lexical sort, keeping paging independent
	// of progress updates and avoids OFFSET over large staging lists.
	rows, err := s.db.Query(ctx, `SELECT id,email,route,group_id,status,stage,error_code,message,account_id,job_id,
 COALESCE(credentials->>'totp_secret','')<>'',updated_at FROM core_account_logins WHERE ($1='' OR id<$1) ORDER BY id DESC LIMIT $2`, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []accountLoginRecord{}
	for rows.Next() {
		var r accountLoginRecord
		if err = rows.Scan(&r.ID, &r.Email, &r.Route, &r.GroupID, &r.Status, &r.Stage, &r.ErrorCode, &r.Message, &r.AccountID, &r.JobID, &r.HasTOTP, &r.Updated); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
func (s *Postgres) setLoginState(ctx context.Context, id, status, stage, code, message, accountID string) error {
	_, err := s.db.Exec(ctx, `UPDATE core_account_logins SET status=$2,stage=$3,error_code=$4,message=$5,
 account_id=CASE WHEN $6='' THEN account_id ELSE $6 END,updated_at=now() WHERE id=$1`, id, status, stage, code, message, accountID)
	return err
}

// installLoginAccount replaces credentials explicitly for the authenticated
// identity, unlike ordinary imports which intentionally retain rotated tokens.
func (a *API) installLoginAccount(ctx context.Context, pg *Postgres, row json.RawMessage) (string, error) {
	incoming, err := parseAccountRow(row, nil)
	if err != nil {
		return "", err
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(row, &fields)
	_ = json.Unmarshal(fields["group_id"], &incoming.GroupID)
	if incoming.GroupID == "" {
		incoming.GroupID = defaultAccountGroup
	}
	e := a.Engine
	n := e.Generator.(*Native)
	e.accountOps.Lock()
	defer e.accountOps.Unlock()
	tx, err := pg.db.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(782471902632)"); err != nil {
		return "", err
	}
	var raw []byte
	var id string
	err = tx.QueryRow(ctx, `SELECT id,data FROM core_accounts WHERE identity_key=NULLIF($1,'') OR access_fingerprint=$2 LIMIT 1 FOR UPDATE`, incoming.IdentityID, Fingerprint(incoming.AccessToken)).Scan(&id, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		if err = tx.Commit(ctx); err != nil {
			return "", err
		}
		added, err := pg.InsertManagedAccounts(withLoginImportScope(ctx, incoming.GroupID), []Account{incoming})
		if err != nil {
			return "", err
		}
		if len(added) != 1 {
			return "", Err(409, "login_account_conflict", "账号同时被其他导入任务写入，请重试保存")
		}
		e.Pool.Add(added)
		return added[0].ID, nil
	}
	if err != nil {
		return "", err
	}
	// Release the DB row lock before waiting for a credential rotation.
	if err = tx.Commit(ctx); err != nil {
		return "", err
	}
	unlock, err := n.lockAccountCredentials(ctx, id)
	if err != nil {
		return "", err
	}
	defer unlock()
	current, ok := e.Pool.Get(id)
	if !ok {
		return "", Err(409, "account_removed", "账号已删除，请重试保存")
	}
	if current.Route != incoming.Route {
		return "", Err(409, "login_route_conflict", "同一身份已有其他线路的账号，未覆盖原凭据，请先明确调整账号线路")
	}
	current.Extra = cloneAccountExtra(current.Extra)
	if current.Extra == nil {
		current.Extra = map[string]json.RawMessage{}
	}
	// Keep group, enabled flag, counters and quota for existing accounts.
	for _, key := range []string{"password", "totp_secret", "source", "source_record"} {
		if value := incoming.Extra[key]; len(value) > 0 {
			current.Extra[key] = value
		}
	}
	if current.LastTokenRefreshAt.After(incoming.LastTokenRefreshAt) {
		// A previous save attempt may already have succeeded in memory and
		// the account may since have rotated again. Never restore that old RT.
		current = e.Pool.replaceLoginCredentials(current)
		if current.ID == "" {
			return "", Err(409, "account_removed", "账号已删除")
		}
		return current.ID, pg.SaveAccount(ctx, current)
	}
	current.AccessToken, current.RefreshToken, current.IDToken = incoming.AccessToken, incoming.RefreshToken, incoming.IDToken
	current.ClientID = incoming.ClientID
	current.LastTokenRefreshAt = incoming.LastTokenRefreshAt
	current.LastTokenRefreshError = ""
	current.LastTokenRefreshErrorAt = time.Time{}
	if incoming.Plan != "" {
		current.Plan = incoming.Plan
	}
	current.DeviceID, current.UserAgent = incoming.DeviceID, incoming.UserAgent
	current = e.Pool.replaceLoginCredentials(current)
	if current.ID == "" {
		return "", Err(409, "account_removed", "账号已删除")
	}
	if err = pg.SaveAccount(ctx, current); err != nil {
		return "", err
	}
	return current.ID, nil
}
func withLoginImportScope(ctx context.Context, group string) context.Context {
	return context.WithValue(ctx, importScopeKey{}, &accountImportScope{GroupID: group})
}
