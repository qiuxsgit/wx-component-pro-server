package tenant

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

func (r *Repository) ListMemberAuthorizers(ctx context.Context, tenantID, accountID int64) ([]string, error) {
	// LEFT JOIN 使无分配的成员仍有一行，并在一次查询内校验成员和角色。
	rows, err := r.db.QueryContext(ctx, `SELECT m.role, ma.authorizer_appid FROM tenant_member m
		LEFT JOIN member_authorizer ma ON ma.tenant_id = m.tenant_id AND ma.account_id = m.account_id
		WHERE m.tenant_id = ? AND m.account_id = ? ORDER BY ma.authorizer_appid`, tenantID, accountID)
	if err != nil {
		return nil, fmt.Errorf("tenant 查询授权方分配: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor
	var role tenantperm.Role
	appIDs := []string{}
	for rows.Next() {
		var appID sql.NullString
		if err := rows.Scan(&role, &appID); err != nil {
			return nil, err
		}
		if role != tenantperm.RoleUser {
			return nil, ErrInvalidAssignment
		}
		if appID.Valid {
			appIDs = append(appIDs, appID.String)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if role == 0 {
		return nil, ErrNotMember
	}
	return appIDs, nil
}

func (r *Repository) ReplaceMemberAuthorizers(ctx context.Context, tenantID, accountID int64, appIDs []string) error {
	// 多行按 appid 顺序取锁，重复提交同一 appid 只分配一次。
	appIDs = slices.Clone(appIDs)
	slices.Sort(appIDs)
	appIDs = slices.Compact(appIDs)
	ids, err := r.nextIDs(ctx, "member_authorizer", len(appIDs))
	if err != nil {
		return err
	}
	return r.withLockedTenant(ctx, tenantID, func(tx *sql.Tx, _ *Tenant) error {
		role, err := memberRole(ctx, tx, tenantID, accountID)
		if err != nil {
			return err
		}
		if role != tenantperm.RoleUser {
			return ErrInvalidAssignment
		}
		for _, appID := range appIDs {
			var owned string
			err := tx.QueryRowContext(ctx, `SELECT appid FROM authorizer WHERE appid = ? AND tenant_id = ? FOR UPDATE`, appID, tenantID).Scan(&owned)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrInvalidAssignment
			}
			if err != nil {
				return err
			}
			if owned != appID {
				return ErrInvalidAssignment
			}
		}
		if err := clearAssignments(ctx, tx, tenantID, accountID); err != nil {
			return err
		}
		now := time.Now()
		for i, appID := range appIDs {
			if _, err := tx.ExecContext(ctx, `INSERT INTO member_authorizer (id,tenant_id,account_id,authorizer_appid,created_at,updated_at)
				VALUES (?,?,?,?,?,?)`, ids[i], tenantID, accountID, appID, now, now); err != nil {
				return err
			}
		}
		return nil
	})
}

func (r *Repository) HasMemberAuthorizer(ctx context.Context, tenantID, accountID int64, appID string) (bool, error) {
	var ok bool
	err := r.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM member_authorizer WHERE tenant_id = ? AND account_id = ? AND authorizer_appid = ?)`, tenantID, accountID, appID).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("tenant 查询成员授权方: %w", err)
	}
	return ok, nil
}
