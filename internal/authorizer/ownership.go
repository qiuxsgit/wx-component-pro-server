package authorizer

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
)

var (
	ErrFilingActive   = errors.New("该账号存在未结束的认证或备案业务")
	ErrOwnedByOther   = errors.New("授权方已被其他租户管理")
	ErrTenantDisabled = errors.New("租户已停用")
)

type OwnershipChange struct{ Previous, Current *int64 }

type ownershipAction int

const (
	claim ownershipAction = iota
	platformClaim
	unbind
	move
)

// ClaimOwnership accepts the appid from a completed exchange. A nil target only confirms authorization.
func (r *Repository) ClaimOwnership(ctx context.Context, appID string, target *int64) (OwnershipChange, error) {
	return r.changeOwnership(ctx, appID, target, claim, nil)
}

// ClaimOwnershipForPlatform allows a disabled target but still checks for a valid previous owner.
func (r *Repository) ClaimOwnershipForPlatform(ctx context.Context, appID string, target *int64) (OwnershipChange, error) {
	return r.changeOwnership(ctx, appID, target, platformClaim, nil)
}

func (r *Repository) UnbindOwnership(ctx context.Context, appID string, current int64) (OwnershipChange, error) {
	return r.changeOwnership(ctx, appID, &current, unbind, nil)
}

// MoveOwnership is the platform's explicit override. Disabled tenants remain administrable.
func (r *Repository) MoveOwnership(ctx context.Context, appID string, target *int64) (OwnershipChange, error) {
	return r.changeOwnership(ctx, appID, target, move, nil)
}

func (r *Repository) changeOwnership(ctx context.Context, appID string, tid *int64, action ownershipAction, registration *RegistrationScope) (OwnershipChange, error) {
	var change OwnershipChange
	// Read committed avoids gap locks when competing claims need to create a missing profile.
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return change, err
	}
	defer tx.Rollback() //nolint:errcheck // no effect after commit
	if tid != nil {
		var status tenant.Status
		err = tx.QueryRowContext(ctx, "SELECT status FROM tenant WHERE id=? FOR UPDATE", *tid).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) {
			return change, tenant.ErrNotFound
		}
		if err != nil {
			return change, err
		}
		if status == tenant.StatusDeleted {
			return change, tenant.ErrNotFound
		}
		if status != tenant.StatusActive && (action == claim || action == unbind) {
			return change, ErrTenantDisabled
		}
	}
	if registration != nil {
		if err = LockRegistrationScope(ctx, tx, *registration); err != nil {
			return change, err
		}
	}
	var stale bool
	var previousBoundAt *time.Time
	var authStatus, accountType int8
	readOwner := func() error {
		return tx.QueryRowContext(ctx, `SELECT tenant_id, COALESCE(unauthorized_at > tenant_bound_at, FALSE),auth_status,account_type,tenant_bound_at
			FROM authorizer WHERE appid=? AND CAST(appid AS BINARY)=? FOR UPDATE`, appID, appID).Scan(&change.Previous, &stale, &authStatus, &accountType, &previousBoundAt)
	}
	err = readOwner()
	if registration != nil && registration.RequireAuthorization {
		// A manually confirmed AppID alone does not establish the account type.
		// Require a verified mini program profile and live credentials under lock.
		if errors.Is(err, sql.ErrNoRows) || (err == nil && accountType != 2) {
			return change, ErrRegistrationScope
		}
		if err != nil {
			return change, err
		}
		var tokenID int64
		err = tx.QueryRowContext(ctx, `SELECT id FROM authorizer_token WHERE authorizer_appid=? AND CAST(authorizer_appid AS BINARY)=? AND refresh_token<>'' FOR UPDATE`, appID, appID).Scan(&tokenID)
		if errors.Is(err, sql.ErrNoRows) {
			return change, ErrRegistrationScope
		}
	}
	if errors.Is(err, sql.ErrNoRows) && (action == claim || action == platformClaim) {
		// Profile retrieval may have failed after the irreversible refresh-token write.
		// Insert only from persisted credentials. A racing full profile must always win.
		err = r.ids.Insert(ctx, "authorizer", func(id int64) error {
			now := time.Now()
			_, err := tx.ExecContext(ctx, `INSERT INTO authorizer (id,appid,auth_status,authorized_at,created_at,updated_at)
				SELECT ?,authorizer_appid,1,?,?,? FROM authorizer_token
				WHERE authorizer_appid=? AND refresh_token<>''`, id, now, now, now, appID)
			return err
		})
		if err == nil || database.IsDuplicateKey(err, ukAuthorizerProfile) {
			err = readOwner()
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		return change, ErrNotFound
	}
	if err != nil {
		return change, err
	}
	if registration != nil && (authStatus != AuthStatusAuthorized || (accountType != 0 && accountType != 2)) {
		return change, ErrRegistrationScope
	}
	same := tid != nil && change.Previous != nil && *tid == *change.Previous
	change.Current = tid
	switch action {
	case claim, platformClaim:
		if tid == nil {
			change.Current = change.Previous
			return change, tx.Commit()
		}
	case unbind:
		if !same {
			return change, ErrNotFound
		}
		change.Current = nil
	}
	if err := guardFiling(ctx, tx, appID, change, previousBoundAt, stale, authStatus); err != nil {
		return OwnershipChange{}, err
	}
	if (action == claim || action == platformClaim) && change.Previous != nil && !same && (!stale || registration != nil) {
		return change, ErrOwnedByOther
	}
	now := time.Now()
	var boundAt *time.Time
	if change.Current != nil {
		boundAt = &now
		if same && !stale && previousBoundAt != nil {
			boundAt = previousBoundAt
		}
	}
	if registration != nil && accountType == 0 {
		// The registration response identifies this app as a mini program even if profile lookup failed.
		accountType = 2
	}
	_, err = tx.ExecContext(ctx, `UPDATE authorizer SET tenant_id=?,tenant_bound_at=?,updated_at=?,account_type=? WHERE appid=?`,
		change.Current, boundAt, now, accountType, appID)
	if err != nil {
		return change, err
	}
	// Close matching partial registrations together with ownership. A later unbind must
	// not make a previously satisfied registration eligible for automatic recovery.
	if accountType == 2 && change.Current != nil {
		_, err = tx.ExecContext(ctx, `UPDATE mp_registration_attempt SET status='succeeded',active_source_appid=NULL,
			recovery='',message='',updated_at=NOW(6),
			events=JSON_ARRAY_APPEND(COALESCE(events,JSON_ARRAY()),'$',JSON_OBJECT('actor_name','系统','message','已加入工作空间','created_at',?))
			WHERE registration_appid=? AND tenant_id=? AND (status='partial' OR (status='processing' AND recovery='authorize_existing'))`,
			now.Format(time.RFC3339Nano), appID, *change.Current)
		if err != nil {
			return change, err
		}
	}
	if same && stale && change.Current != nil {
		// 以数据库实际存下的微秒时间作为新版本，旧成员分配不自动恢复。
		var rebound time.Time
		if err = tx.QueryRowContext(ctx, `SELECT tenant_bound_at FROM authorizer WHERE appid=? AND tenant_id=? AND (unauthorized_at IS NULL OR unauthorized_at<=tenant_bound_at)`, appID, *tid).Scan(&rebound); err != nil {
			return OwnershipChange{}, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE mp_filing_application SET ownership=?,revision=revision+1,updated_at=NOW(6) WHERE active_appid=? AND tenant_id=?`, strconv.FormatInt(rebound.UnixMicro(), 10), appID, *tid); err != nil {
			return change, err
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM member_authorizer WHERE authorizer_appid=?", appID); err != nil {
			return change, err
		}
	}
	if change.Previous != nil && (change.Current == nil || !same) {
		if _, err = tx.ExecContext(ctx, "DELETE FROM project_authorizer WHERE appid=?", appID); err != nil {
			return change, err
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM access_key_authorizer WHERE authorizer_appid=?", appID); err != nil {
			return change, err
		}
		// 回迁后旧编辑页也不能重新提交已清理的授权。一个账号命中多条策略时只推进一次版本。
		if _, err = tx.ExecContext(ctx, `UPDATE tenant_access_key k JOIN access_key_policy_binding b ON b.key_id=k.id
			SET k.version=k.version+1,k.updated_at=? WHERE b.authorizer_appid=? AND k.tenant_id=?`, now, appID, *change.Previous); err != nil {
			return change, err
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM access_key_policy_binding WHERE authorizer_appid=?", appID); err != nil {
			return change, err
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM member_authorizer WHERE authorizer_appid=?", appID); err != nil {
			return change, err
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM authorizer_endpoint WHERE authorizer_appid=?", appID); err != nil {
			return change, err
		}
	}
	return change, tx.Commit()
}

// 与提交事务共用授权方行锁，再读该账号唯一在办申请。只有未发起的草稿可以随迁移失效。
func guardFiling(ctx context.Context, tx *sql.Tx, appid string, change OwnershipChange, bound *time.Time, stale bool, authStatus int8) error {
	var tid int64
	var state, ownership string
	var sending bool
	err := tx.QueryRowContext(ctx, `SELECT tenant_id,ownership,state,sending FROM mp_filing_application WHERE active_appid=? FOR UPDATE`, appid).Scan(&tid, &ownership, &state, &sending)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if change.Previous == nil || tid != *change.Previous || bound == nil || ownership != strconv.FormatInt(bound.UnixMicro(), 10) {
		return ErrFilingActive
	}
	if change.Current != nil && *change.Current == tid {
		if stale && authStatus != AuthStatusAuthorized {
			return ErrFilingActive
		}
		return nil
	}
	if state != "draft" || sending {
		return ErrFilingActive
	}
	_, err = tx.ExecContext(ctx, `UPDATE mp_filing_application SET active_appid=NULL,state='discarded',snapshot_enc=NULL,material_refs=NULL,
 revision=revision+1,updated_at=NOW(6) WHERE active_appid=?`, appid)
	return err
}
