package authorizer

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
)

var (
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
			FROM authorizer WHERE appid=? FOR UPDATE`, appID).Scan(&change.Previous, &stale, &authStatus, &accountType, &previousBoundAt)
	}
	err = readOwner()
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
		if change.Previous != nil && !same && !stale {
			return change, ErrOwnedByOther
		}
	case unbind:
		if !same {
			return change, ErrNotFound
		}
		change.Current = nil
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
	if change.Previous != nil && (change.Current == nil || !same) {
		if _, err = tx.ExecContext(ctx, "DELETE FROM project_authorizer WHERE appid=?", appID); err != nil {
			return change, err
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM access_key_authorizer WHERE authorizer_appid=?", appID); err != nil {
			return change, err
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM member_authorizer WHERE authorizer_appid=?", appID); err != nil {
			return change, err
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM official_reply WHERE authorizer_appid=?", appID); err != nil {
			return change, err
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM authorizer_endpoint WHERE authorizer_appid=?", appID); err != nil {
			return change, err
		}
	}
	return change, tx.Commit()
}
