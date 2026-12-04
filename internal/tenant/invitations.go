package tenant

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

const invitationSelect = `SELECT i.id, i.tenant_id, t.name, i.phone, i.role, i.inviter_account_id,
	i.status, i.expires_at, i.created_at, i.updated_at FROM tenant_invitation i JOIN tenant t ON t.id = i.tenant_id`

func scanInvitation(row rowScanner) (*Invitation, error) {
	var i Invitation
	err := row.Scan(&i.ID, &i.TenantID, &i.TenantName, &i.Phone, &i.Role, &i.InviterAccountID, &i.Status, &i.ExpiresAt, &i.CreatedAt, &i.UpdatedAt)
	return &i, err
}

func (r *Repository) listInvitations(ctx context.Context, filter string, args ...any) ([]Invitation, error) {
	rows, err := r.db.QueryContext(ctx, invitationSelect+" WHERE "+filter+" ORDER BY i.created_at DESC", args...)
	if err != nil {
		return nil, fmt.Errorf("tenant 查询邀请: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor
	out := []Invitation{}
	for rows.Next() {
		i, err := scanInvitation(rows)
		if err != nil {
			return nil, fmt.Errorf("tenant 读取邀请: %w", err)
		}
		out = append(out, *i)
	}
	return out, rows.Err()
}

func (r *Repository) ListInvitations(ctx context.Context, tenantID int64) ([]Invitation, error) {
	return r.listInvitations(ctx, "i.tenant_id = ? AND t.status <> ?", tenantID, StatusDeleted)
}

func (r *Repository) ListPendingInvitations(ctx context.Context, phone string) ([]Invitation, error) {
	return r.listInvitations(ctx, "i.phone = ? AND i.status = ? AND i.expires_at > ? AND t.status = ?", phone, InvitationPending, time.Now(), StatusActive)
}

func (r *Repository) Invite(ctx context.Context, tenantID, inviterID int64, phone string, role tenantperm.Role) (*Invitation, error) {
	if !role.Configurable() {
		return nil, tenantperm.ErrRoleNotConfigurable
	}
	id, err := r.ids.Next(ctx, "tenant_invitation")
	if err != nil {
		return nil, fmt.Errorf("tenant 邀请取号: %w", err)
	}
	var inv Invitation
	err = r.withLockedTenant(ctx, tenantID, func(tx *sql.Tx, tn *Tenant) error {
		if err := requireMemberManager(ctx, tx, tn, inviterID, role); err != nil {
			return err
		}
		now := time.Now().Truncate(time.Microsecond)
		var member, pending bool
		if err := tx.QueryRowContext(ctx, `SELECT
			EXISTS(SELECT 1 FROM tenant_member m JOIN account a ON a.id = m.account_id WHERE m.tenant_id = ? AND a.phone = ?),
			EXISTS(SELECT 1 FROM tenant_invitation WHERE tenant_id = ? AND phone = ? AND status = ? AND expires_at > ?)`,
			tenantID, phone, tenantID, phone, InvitationPending, now).Scan(&member, &pending); err != nil {
			return err
		}
		if member {
			return ErrAlreadyMember
		}
		if pending {
			return ErrInvitationPending
		}
		inv = Invitation{ID: id, TenantID: tenantID, TenantName: tn.Name, Phone: phone, Role: role, InviterAccountID: inviterID,
			Status: InvitationPending, ExpiresAt: now.Add(7 * 24 * time.Hour), CreatedAt: now, UpdatedAt: now}
		_, err := tx.ExecContext(ctx, `INSERT INTO tenant_invitation
			(id,tenant_id,phone,role,inviter_account_id,status,expires_at,created_at,updated_at) VALUES (?,?,?,?,?,?,?,?,?)`,
			id, tenantID, phone, role, inviterID, inv.Status, inv.ExpiresAt, now, now)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &inv, nil
}

// 持租户锁后重新取邀请，避免等待期间邀请被处理或过期。
func pendingInvitation(ctx context.Context, tx *sql.Tx, tenantID, invitationID int64) (*Invitation, error) {
	i, err := scanInvitation(tx.QueryRowContext(ctx, invitationSelect+" WHERE i.id = ? AND i.tenant_id = ?", invitationID, tenantID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if i.Status != InvitationPending || !i.ExpiresAt.After(time.Now()) {
		return nil, ErrInvitationClosed
	}
	return i, nil
}

func setInvitationStatus(ctx context.Context, tx *sql.Tx, invitation *Invitation, status InvitationStatus, now time.Time) error {
	invitation.Status, invitation.UpdatedAt = status, now
	_, err := tx.ExecContext(ctx, `UPDATE tenant_invitation SET status = ?, updated_at = ? WHERE id = ?`, status, now, invitation.ID)
	return err
}

func (r *Repository) RevokeInvitation(ctx context.Context, tenantID, actorID, invitationID int64) error {
	return r.withLockedTenant(ctx, tenantID, func(tx *sql.Tx, tn *Tenant) error {
		i, err := pendingInvitation(ctx, tx, tenantID, invitationID)
		if err != nil {
			return err
		}
		if err := requireMemberManager(ctx, tx, tn, actorID, i.Role); err != nil {
			return err
		}
		return setInvitationStatus(ctx, tx, i, InvitationRevoked, time.Now())
	})
}

// RespondInvitation 成功时返回已提交的邀请。核实收件人后若处理失败，返回邀请 ID 和租户 ID 供审计。
func (r *Repository) RespondInvitation(ctx context.Context, invitationID, accountID int64, phone string, accept bool) (*Invitation, error) {
	// 先用已登录账号的手机号定位租户，再按统一顺序锁租户并检查邀请状态。
	var tenantID int64
	err := r.db.QueryRowContext(ctx, `SELECT i.tenant_id FROM tenant_invitation i JOIN account a ON a.phone = i.phone
		WHERE i.id = ? AND a.id = ? AND i.phone = ?`, invitationID, accountID, phone).Scan(&tenantID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("tenant 定位邀请: %w", err)
	}
	audit := &Invitation{ID: invitationID, TenantID: tenantID}
	var memberID int64
	if accept {
		memberID, err = r.ids.Next(ctx, "tenant_member")
		if err != nil {
			return audit, fmt.Errorf("tenant 成员取号: %w", err)
		}
	}
	var inv *Invitation
	err = r.withLockedTenant(ctx, tenantID, func(tx *sql.Tx, tn *Tenant) error {
		var err error
		inv, err = pendingInvitation(ctx, tx, tenantID, invitationID)
		if err != nil {
			return err
		}
		now := time.Now().Truncate(time.Microsecond)
		if !accept {
			return setInvitationStatus(ctx, tx, inv, InvitationDeclined, now)
		}
		if tn.Status != StatusActive {
			return ErrDisabled
		}
		if _, err := memberRole(ctx, tx, tenantID, accountID); err == nil {
			return ErrAlreadyMember
		} else if !errors.Is(err, ErrNotMember) {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO tenant_member (id,tenant_id,account_id,role,created_at,updated_at) VALUES (?,?,?,?,?,?)`,
			memberID, tenantID, accountID, inv.Role, now, now); err != nil {
			return err
		}
		return setInvitationStatus(ctx, tx, inv, InvitationAccepted, now)
	})
	if err != nil {
		return audit, err
	}
	return inv, nil
}
