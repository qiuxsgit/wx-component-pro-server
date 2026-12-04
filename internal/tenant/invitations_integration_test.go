//go:build integration

package tenant_test

import (
	"errors"
	"sync"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func TestInvitationLifecycle(t *testing.T) {
	e := newEnv(t)
	r, ctx := e.tenants, t.Context()
	owner, admin, target := e.newAccount(t, "0140"), e.newAccount(t, "0141"), e.newAccount(t, "0142")
	tid := e.createTenant(t, owner)
	e.join(t, tid, owner.ID, admin, tenantperm.RoleAdmin)
	_, err := r.Invite(ctx, tid, owner.ID, admin.Phone, tenantperm.RoleUser)
	requireError(t, err, tenant.ErrAlreadyMember)
	_, err = r.Invite(ctx, tid, admin.ID, target.Phone, tenantperm.RoleAdmin)
	requireError(t, err, tenant.ErrForbidden)
	inv, err := r.Invite(ctx, tid, owner.ID, target.Phone, tenantperm.RoleAdmin)
	requireError(t, err, nil)
	if inv.ExpiresAt.Sub(inv.CreatedAt) != 7*24*time.Hour || inv.Status != tenant.InvitationPending || inv.TenantName != namePrefix+"members" {
		t.Fatalf("invitation = %+v", inv)
	}
	_, err = r.Invite(ctx, tid, owner.ID, target.Phone, tenantperm.RoleUser)
	requireError(t, err, tenant.ErrInvitationPending)
	requireError(t, r.RevokeInvitation(ctx, tid, admin.ID, inv.ID), tenant.ErrForbidden)
	result, err := r.RespondInvitation(ctx, inv.ID, admin.ID, admin.Phone, true)
	requireError(t, err, tenant.ErrNotFound)
	if result != nil {
		t.Fatalf("wrong recipient received invitation %+v", result)
	}
	requireError(t, r.RevokeInvitation(ctx, tid, owner.ID, inv.ID), nil)
	_, err = r.RespondInvitation(ctx, inv.ID, target.ID, target.Phone, true)
	requireError(t, err, tenant.ErrInvitationClosed)
	expired, err := r.Invite(ctx, tid, admin.ID, target.Phone, tenantperm.RoleUser)
	requireError(t, err, nil)
	testdb.Exec(t, e.db, `UPDATE tenant_invitation SET expires_at = ? WHERE id = ?`, time.Now().Add(-time.Hour), expired.ID)
	result, err = r.RespondInvitation(ctx, expired.ID, target.ID, admin.Phone, true)
	requireError(t, err, tenant.ErrNotFound)
	if result != nil {
		t.Fatalf("wrong phone received invitation %+v", result)
	}
	result, err = r.RespondInvitation(ctx, expired.ID, target.ID, target.Phone, true)
	requireError(t, err, tenant.ErrInvitationClosed)
	if result == nil || *result != (tenant.Invitation{ID: expired.ID, TenantID: tid}) {
		t.Fatalf("expired invitation audit identifiers = %+v", result)
	}
	list, err := r.ListPendingInvitations(ctx, target.Phone)
	if err != nil || len(list) != 0 {
		t.Fatalf("expired inbox = %+v, %v", list, err)
	}
	declined, err := r.Invite(ctx, tid, admin.ID, target.Phone, tenantperm.RoleUser)
	requireError(t, err, nil)
	list, err = r.ListPendingInvitations(ctx, target.Phone)
	if err != nil || len(list) != 1 || list[0].ID != declined.ID {
		t.Fatalf("pending = %+v, %v", list, err)
	}
	result, err = r.RespondInvitation(ctx, declined.ID, target.ID, target.Phone, false)
	requireError(t, err, nil)
	if result == nil || result.ID != declined.ID || result.TenantID != tid || result.Status != tenant.InvitationDeclined {
		t.Fatalf("declined = %+v", result)
	}
	list, err = r.ListInvitations(ctx, tid)
	if err != nil || len(list) != 4 || list[0].Status != tenant.InvitationDeclined {
		t.Fatalf("tenant invitations = %+v, %v", list, err)
	}
	requireError(t, r.SetMemberRole(ctx, tid, owner.ID, admin.ID, tenantperm.RoleUser), nil)
	_, err = r.Invite(ctx, tid, admin.ID, target.Phone, tenantperm.RoleUser)
	requireError(t, err, tenant.ErrForbidden)
}

func TestDisabledWorkspaceInvitationCannotBeAccepted(t *testing.T) {
	e := newEnv(t)
	r, ctx := e.tenants, t.Context()
	owner, target := e.newAccount(t, "0152"), e.newAccount(t, "0153")
	tid := e.createTenant(t, owner)
	inv, err := r.Invite(ctx, tid, owner.ID, target.Phone, tenantperm.RoleUser)
	requireError(t, err, nil)
	requireError(t, r.SetStatus(ctx, tid, tenant.StatusDisabled), nil)

	list, err := r.ListPendingInvitations(ctx, target.Phone)
	if err != nil || len(list) != 0 {
		t.Errorf("disabled workspace inbox = %+v, %v", list, err)
	}
	if _, err := r.RespondInvitation(ctx, inv.ID, target.ID, target.Phone, true); err == nil {
		t.Error("accepted an invitation to a disabled workspace")
	}
	_, err = r.GetMember(ctx, tid, target.ID)
	requireError(t, err, tenant.ErrNotMember)
}

func TestConcurrentAcceptJoinsOnce(t *testing.T) {
	e := newEnv(t)
	r, ctx := e.tenants, t.Context()
	owner, target := e.newAccount(t, "0150"), e.newAccount(t, "0151")
	tid := e.createTenant(t, owner)
	inv, err := r.Invite(ctx, tid, owner.ID, target.Phone, tenantperm.RoleUser)
	requireError(t, err, nil)
	start := make(chan struct{})
	results := make([]error, 5)
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() { <-start; _, results[i] = r.RespondInvitation(ctx, inv.ID, target.ID, target.Phone, true) })
	}
	close(start)
	wg.Wait()
	var ok int
	for _, err := range results {
		if err == nil {
			ok++
		} else if !errors.Is(err, tenant.ErrInvitationClosed) {
			t.Fatalf("accept = %v", err)
		}
	}
	if ok != 1 {
		t.Fatalf("%d accepted", ok)
	}
	m, err := r.GetMember(ctx, tid, target.ID)
	if err != nil || m.Role != tenantperm.RoleUser {
		t.Fatalf("member = %+v, %v", m, err)
	}
}
