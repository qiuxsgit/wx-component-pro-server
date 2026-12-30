package mpregistration

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
)

const attemptTable = "mp_registration_attempt"

const sourceEligible = `a.account_type=1 AND a.auth_status=1
	AND JSON_EXTRACT(a.raw_info,'$.verify_type_info.id')=CAST('0' AS JSON)
	AND JSON_CONTAINS(a.func_ids,'27')`

const attemptFields = `id,source_appid,source_name,status,registration_appid,verification,recovery,message,request_id,
	created_at,expires_at,tenant_id,account_id,state_hash,expires_at <= CURRENT_TIMESTAMP(6),kind,platform_actor,actor_version,
	IF(platform_actor,'平台管理员',COALESCE(NULLIF((SELECT nickname FROM account WHERE account.id=mp_registration_attempt.account_id),''),CONCAT('成员 #',account_id)))`

type Repository struct {
	db  *sql.DB
	ids *idgen.Generator
}

func NewRepository(db *sql.DB, ids *idgen.Generator) *Repository {
	return &Repository{db: db, ids: ids}
}

func (r *Repository) listSources(ctx context.Context, tenantID int64) ([]Source, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT a.appid,a.nick_name,a.service_type FROM authorizer a
		WHERE a.tenant_id=? AND `+sourceEligible+` ORDER BY a.created_at,a.appid`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only cursor
	out := []Source{}
	for rows.Next() {
		var s Source
		if err := rows.Scan(&s.AppID, &s.Name, &s.ServiceType); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

type scanner interface{ Scan(...any) error }

func scanAttempt(row scanner) (storedAttempt, error) {
	var a storedAttempt
	err := row.Scan(&a.ID, &a.SourceAppID, &a.SourceName, &a.Status, &a.AppID, &a.Verification, &a.Recovery,
		&a.Message, &a.RequestID, &a.CreatedAt, &a.ExpiresAt, &a.tenantID, &a.accountID, &a.stateHash, &a.pastDue, &a.Kind, &a.platform, &a.actorVersion, &a.ActorName)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return a, err
}

func (r *Repository) get(ctx context.Context, actor Actor, id int64) (storedAttempt, error) {
	return scanAttempt(r.db.QueryRowContext(ctx, `SELECT `+attemptFields+` FROM mp_registration_attempt
		WHERE id=? AND tenant_id=?`, id, actor.TenantID))
}

func (r *Repository) latest(ctx context.Context, actor Actor) (storedAttempt, error) {
	return scanAttempt(r.db.QueryRowContext(ctx, `SELECT `+attemptFields+` FROM mp_registration_attempt
		WHERE tenant_id=? ORDER BY created_at DESC,id DESC LIMIT 1`, actor.TenantID))
}

// Filter before pagination, including computed expiration and accounts reauthorized after creation.
const displayStatus = `CASE
 WHEN status IN ('partial','processing') AND registration_appid<>'' AND
 (status='partial' OR expires_at<=NOW(6)) AND EXISTS (SELECT 1 FROM authorizer a WHERE
 a.appid=registration_appid AND a.tenant_id=mp_registration_attempt.tenant_id AND a.auth_status=1) THEN 'succeeded'
 WHEN status IN ('awaiting_confirmation','processing') AND expires_at<=NOW(6) THEN
 CASE WHEN kind<>'official' AND registration_appid='' THEN 'unknown' WHEN status='awaiting_confirmation' THEN 'expired'
 WHEN registration_appid<>'' THEN 'partial' ELSE 'unknown' END
 ELSE status END`

func (r *Repository) list(ctx context.Context, actor Actor, filter Filter) ([]storedAttempt, int64, error) {
	scope := ` FROM mp_registration_attempt WHERE tenant_id=?`
	args := []any{actor.TenantID}
	if filter.Kind != "" {
		scope += " AND kind=?"
		args = append(args, filter.Kind)
	}
	if filter.Status != "" {
		if filter.Status == authorizeExisting || filter.Status == contactPlatform {
			scope += " AND recovery=?"
			args = append(args, filter.Status)
			filter.Status = string(Partial)
		}
		scope += " AND " + displayStatus + "=?"
		args = append(args, filter.Status)
	}
	if q := strings.TrimSpace(filter.Keyword); q != "" {
		scope += " AND (LOCATE(?,source_name)>0 OR registration_appid=? OR source_appid=? OR CAST(id AS CHAR)=?)"
		args = append(args, q, q, q, strings.TrimPrefix(q, "R"))
	}
	var total int64
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*)`+scope, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := r.db.QueryContext(ctx, `SELECT `+attemptFields+scope+` ORDER BY created_at DESC,id DESC LIMIT ? OFFSET ?`,
		append(args, filter.Limit, filter.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close() //nolint:errcheck // read-only cursor
	items := make([]storedAttempt, 0, filter.Limit)
	for rows.Next() {
		attempt, err := scanAttempt(rows)
		if err != nil {
			return nil, 0, err
		}
		items = append(items, attempt)
	}
	return items, total, rows.Err()
}

type queryRower interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func lookupSource(ctx context.Context, db queryRower, tenantID int64, appid string) (string, error) {
	var name string
	err := db.QueryRowContext(ctx, `SELECT a.nick_name FROM authorizer a
		WHERE a.tenant_id=? AND a.appid=? AND `+sourceEligible, tenantID, appid).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrSource
	}
	return name, err
}

func attached(ctx context.Context, db queryRower, tenantID int64, appid string) (bool, error) {
	var ok bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM authorizer WHERE appid=? AND tenant_id=? AND auth_status=1)`, appid, tenantID).Scan(&ok)
	return ok, err
}

func (r *Repository) start(ctx context.Context, actor Actor, appid string, ack int64, stateHash []byte) (StartResult, error) {
	got, err := r.insert(ctx, actor, appid, ack, stateHash)
	if database.IsDuplicateKey(err, "uk_mp_registration_active_source") {
		return r.insert(ctx, actor, appid, ack, stateHash)
	}
	return got, err
}

func (r *Repository) insert(ctx context.Context, actor Actor, appid string, ack int64, stateHash []byte) (StartResult, error) {
	var result StartResult
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return result, err
	}
	defer tx.Rollback() //nolint:errcheck // no effect after commit

	name, err := lookupSource(ctx, tx, actor.TenantID, appid)
	if err != nil {
		return result, err
	}
	prev, err := scanAttempt(tx.QueryRowContext(ctx, `SELECT `+attemptFields+` FROM mp_registration_attempt WHERE active_source_appid=? FOR UPDATE`, appid))
	if err != nil && !errors.Is(err, ErrNotFound) {
		return result, err
	}
	if err == nil {
		if prev.tenantID != actor.TenantID && prev.status() != Expired {
			return result, ErrConflict
		}
		kind, err := sourceConflict(ctx, tx, prev, ack)
		if err != nil {
			return result, err
		}
		if kind != "" {
			result.Conflict = &Conflict{Kind: kind, AttemptID: prev.ID, OwnAttempt: prev.tenantID == actor.TenantID}
			return result, nil
		}
		if _, err = tx.ExecContext(ctx, `UPDATE mp_registration_attempt SET active_source_appid=NULL WHERE id=?`, prev.ID); err != nil {
			return result, err
		}
	}

	var next storedAttempt
	err = r.ids.Insert(ctx, attemptTable, func(id int64) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO mp_registration_attempt
			(id,tenant_id,account_id,source_appid,source_name,active_source_appid,state_hash,platform_actor,actor_version,status,expires_at,created_at,updated_at)
			VALUES (?,?,?,?,?,?,?,?,?,'awaiting_confirmation',CURRENT_TIMESTAMP(6)+INTERVAL 10 MINUTE,CURRENT_TIMESTAMP(6),CURRENT_TIMESTAMP(6))`,
			id, actor.TenantID, actor.AccountID, appid, name, appid, stateHash, actor.Platform, actor.SessionVersion)
		if err == nil {
			next, err = scanAttempt(tx.QueryRowContext(ctx, `SELECT `+attemptFields+` FROM mp_registration_attempt WHERE id=?`, id))
		}
		return err
	})
	if err != nil {
		return result, err
	}
	if err = tx.Commit(); err != nil {
		return result, err
	}
	result.Attempt = &next.Attempt
	return result, nil
}

func sourceConflict(ctx context.Context, tx *sql.Tx, previous storedAttempt, ack int64) (string, error) {
	switch previous.status() {
	case Awaiting, Processing:
		return "active", nil
	case Partial:
		ok, err := attached(ctx, tx, previous.tenantID, previous.AppID)
		if ok || err != nil {
			return "", err
		}
		fallthrough
	case Unknown:
		if ack != previous.ID {
			return "review_required", nil
		}
	}
	return "", nil
}

func (r *Repository) acquire(ctx context.Context, id int64, requestID string, ticketHash []byte, scope authorizer.RegistrationScope) (bool, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback() //nolint:errcheck // no effect after commit
	if err = authorizer.LockRegistrationScope(ctx, tx, scope); err != nil {
		return false, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE mp_registration_attempt t
		JOIN authorizer a ON a.appid=t.source_appid AND a.tenant_id=t.tenant_id
		SET t.status='processing',t.ticket_hash=?,t.request_id=?,
		    t.expires_at=CURRENT_TIMESTAMP(6)+INTERVAL 60 SECOND,t.updated_at=CURRENT_TIMESTAMP(6)
		WHERE t.id=? AND t.status='awaiting_confirmation' AND t.expires_at > CURRENT_TIMESTAMP(6) AND `+sourceEligible,
		ticketHash, requestID, id)
	if database.IsDuplicateKey(err, "uk_mp_registration_ticket") {
		return false, ErrTicket
	}
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	return true, tx.Commit()
}

func (r *Repository) finishAwaiting(ctx context.Context, id int64, status Status, message string) error {
	_, err := r.db.ExecContext(ctx, `UPDATE mp_registration_attempt
		SET status=?,message=?,active_source_appid=NULL,updated_at=CURRENT_TIMESTAMP(6)
		WHERE id=? AND status='awaiting_confirmation' AND expires_at > CURRENT_TIMESTAMP(6)`, status, message, id)
	return err
}

func (r *Repository) save(ctx context.Context, a Attempt) error {
	_, err := r.db.ExecContext(ctx, `UPDATE mp_registration_attempt SET status=?,registration_appid=?,verification=?,
		recovery=?,message=?,updated_at=CURRENT_TIMESTAMP(6),
		active_source_appid=IF(? IN ('succeeded','failed'),NULL,active_source_appid)
		WHERE id=? AND status IN ('processing','unknown')`,
		a.Status, a.AppID, a.Verification, a.Recovery, a.Message, a.Status, a.ID)
	return err
}
