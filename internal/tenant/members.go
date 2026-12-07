package tenant

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

// 同一租户的成员、邀请和授权方分配写操作均先锁租户，再读取当前角色与归属。
func (r *Repository) withLockedTenant(ctx context.Context, tenantID int64, write func(*sql.Tx, *Tenant) error) error {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return fmt.Errorf("tenant 开事务: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // Commit 后返回 ErrTxDone

	q := "SELECT " + tenantColumns + " FROM tenant t WHERE t.id = ? AND t.status <> ? FOR UPDATE"
	tn, err := scanTenant(tx.QueryRowContext(ctx, q, tenantID, StatusDeleted))
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("tenant 锁租户: %w", err)
	}
	if err := write(tx, tn); err != nil {
		return fmt.Errorf("tenant 写入租户 %d: %w", tenantID, err)
	}
	return tx.Commit()
}

func memberRole(ctx context.Context, tx *sql.Tx, tenantID, accountID int64) (tenantperm.Role, error) {
	var role tenantperm.Role
	err := tx.QueryRowContext(ctx, `SELECT role FROM tenant_member WHERE tenant_id = ? AND account_id = ?`, tenantID, accountID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotMember
	}
	return role, err
}

// 管理 admin 专属 owner；管理 user 也允许持 member.manage 的 admin。
func requireMemberManager(ctx context.Context, tx *sql.Tx, tn *Tenant, actorID int64, targetRole tenantperm.Role) error {
	if !targetRole.Configurable() {
		return ErrForbidden
	}
	if actorID == tn.OwnerAccountID {
		return nil
	}
	role, err := memberRole(ctx, tx, tn.ID, actorID)
	if err != nil {
		return err
	}
	if role != tenantperm.RoleAdmin || targetRole != tenantperm.RoleUser {
		return ErrForbidden
	}
	var permitted bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tenant_role_permission
		WHERE tenant_id = ? AND role = ? AND permission_key = ?)`, tn.ID, role, tenantperm.MemberManage).Scan(&permitted)
	if err != nil {
		return err
	}
	if !permitted {
		return ErrForbidden
	}
	return nil
}

// Delete 注销无授权方的租户，保留租户行和操作日志。
func (r *Repository) Delete(ctx context.Context, tenantID, ownerID int64) error {
	return r.withLockedTenant(ctx, tenantID, func(tx *sql.Tx, tn *Tenant) error {
		if tn.OwnerAccountID != ownerID {
			return ErrForbidden
		}
		var bound bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM authorizer WHERE tenant_id = ?)`, tenantID).Scan(&bound); err != nil {
			return err
		}
		if bound {
			return ErrTenantHasAuthorizers
		}
		for _, table := range []string{"tenant_member", "tenant_role_permission", "tenant_invitation", "template_project_tenant", "member_authorizer"} {
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE tenant_id = ?", tenantID); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE tenant SET status = ?, updated_at = ? WHERE id = ?`, StatusDeleted, time.Now(), tenantID)
		return err
	})
}

func clearAssignments(ctx context.Context, tx *sql.Tx, tenantID, accountID int64) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM member_authorizer WHERE tenant_id = ? AND account_id = ?`, tenantID, accountID)
	return err
}

// TransferOwner 将目标成员提升为 owner、原 owner 降为 admin。
func (r *Repository) TransferOwner(ctx context.Context, tenantID, ownerID, targetID int64) error {
	return r.withLockedTenant(ctx, tenantID, func(tx *sql.Tx, tn *Tenant) error {
		if tn.OwnerAccountID != ownerID || ownerID == targetID {
			return ErrForbidden
		}
		role, err := memberRole(ctx, tx, tenantID, targetID)
		if err != nil {
			return err
		}
		if role == tenantperm.RoleUser {
			if err := clearAssignments(ctx, tx, tenantID, targetID); err != nil {
				return err
			}
		}
		now := time.Now()
		if _, err := tx.ExecContext(ctx, `UPDATE tenant_member SET role = CASE account_id WHEN ? THEN ? ELSE ? END, updated_at = ?
			WHERE tenant_id = ? AND account_id IN (?, ?)`, targetID, tenantperm.RoleOwner, tenantperm.RoleAdmin, now, tenantID, ownerID, targetID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE tenant SET owner_account_id = ?, updated_at = ? WHERE id = ?`, targetID, now, tenantID)
		return err
	})
}

func (r *Repository) SetMemberRole(ctx context.Context, tenantID, ownerID, targetID int64, role tenantperm.Role) error {
	if !role.Configurable() {
		return tenantperm.ErrRoleNotConfigurable
	}
	return r.withLockedTenant(ctx, tenantID, func(tx *sql.Tx, tn *Tenant) error {
		if ownerID != tn.OwnerAccountID || targetID == tn.OwnerAccountID {
			return ErrForbidden
		}
		current, err := memberRole(ctx, tx, tenantID, targetID)
		if err != nil {
			return err
		}
		if current == role {
			return nil
		}
		if role == tenantperm.RoleAdmin {
			if err := clearAssignments(ctx, tx, tenantID, targetID); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE tenant_member SET role = ?, updated_at = ? WHERE tenant_id = ? AND account_id = ?`, role, time.Now(), tenantID, targetID)
		return err
	})
}

func deleteMember(ctx context.Context, tx *sql.Tx, tenantID, accountID int64) error {
	if err := clearAssignments(ctx, tx, tenantID, accountID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM tenant_member WHERE tenant_id = ? AND account_id = ?`, tenantID, accountID)
	return err
}

func (r *Repository) RemoveMember(ctx context.Context, tenantID, actorID, targetID int64) error {
	return r.withLockedTenant(ctx, tenantID, func(tx *sql.Tx, tn *Tenant) error {
		role, err := memberRole(ctx, tx, tenantID, targetID)
		if err != nil {
			return err
		}
		if err := requireMemberManager(ctx, tx, tn, actorID, role); err != nil {
			return err
		}
		return deleteMember(ctx, tx, tenantID, targetID)
	})
}

func (r *Repository) Leave(ctx context.Context, tenantID, accountID int64) error {
	return r.withLockedTenant(ctx, tenantID, func(tx *sql.Tx, tn *Tenant) error {
		if tn.OwnerAccountID == accountID {
			return ErrOwnerCannotLeave
		}
		if _, err := memberRole(ctx, tx, tenantID, accountID); err != nil {
			return err
		}
		return deleteMember(ctx, tx, tenantID, accountID)
	})
}
