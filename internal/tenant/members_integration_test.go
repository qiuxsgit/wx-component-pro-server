//go:build integration

package tenant_test

import (
	"errors"
	"slices"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func (e env) createTenant(t *testing.T, owner *account.Account) int64 {
	t.Helper()
	tn, err := e.tenants.Create(t.Context(), tenant.CreateParams{Name: namePrefix + "members", OwnerAccountID: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	return tn.ID
}

func (e env) join(t *testing.T, tid, owner int64, acc *account.Account, role tenantperm.Role) {
	t.Helper()
	inv, err := e.tenants.Invite(t.Context(), tid, owner, acc.Phone, role)
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := e.tenants.RespondInvitation(t.Context(), inv.ID, acc.ID, acc.Phone, true)
	requireError(t, err, nil)
	if accepted == nil || accepted.ID != inv.ID || accepted.TenantID != tid || accepted.Status != tenant.InvitationAccepted {
		t.Fatalf("accepted = %+v", accepted)
	}
}

func requireError(t *testing.T, got, want error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestMemberRolesAndOwnership(t *testing.T) {
	e := newEnv(t)
	r, ctx := e.tenants, t.Context()
	owner, user, admin := e.newAccount(t, "0110"), e.newAccount(t, "0111"), e.newAccount(t, "0112")
	tid := e.createTenant(t, owner)
	e.join(t, tid, owner.ID, user, tenantperm.RoleUser)
	e.join(t, tid, owner.ID, admin, tenantperm.RoleAdmin)
	e.authorizer(t, tid, "itest-member-transfer")
	requireError(t, r.ReplaceMemberAuthorizers(ctx, tid, user.ID, []string{"itest-member-transfer"}), nil)
	requireError(t, r.Leave(ctx, tid, owner.ID), tenant.ErrOwnerCannotLeave)
	requireError(t, r.TransferOwner(ctx, tid, owner.ID, user.ID), nil)
	tn, err := r.Get(ctx, tid)
	if err != nil || tn.OwnerAccountID != user.ID {
		t.Fatalf("tenant = %+v, %v", tn, err)
	}
	if tn.UpdatedAt.Before(tn.CreatedAt) {
		t.Fatalf("transfer updated_at %v precedes created_at %v", tn.UpdatedAt, tn.CreatedAt)
	}
	var aligned int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM tenant_member WHERE tenant_id = ? AND account_id IN (?, ?) AND updated_at = ?`, tid, user.ID, owner.ID, tn.UpdatedAt).Scan(&aligned); err != nil || aligned != 2 {
		t.Fatalf("members matching transfer timestamp = %d, %v", aligned, err)
	}
	for id, role := range map[int64]tenantperm.Role{user.ID: tenantperm.RoleOwner, owner.ID: tenantperm.RoleAdmin} {
		m, err := r.GetMember(ctx, tid, id)
		if err != nil || m.Role != role {
			t.Fatalf("member = %+v, %v", m, err)
		}
	}
	if ok, err := r.HasMemberAuthorizer(ctx, tid, user.ID, "itest-member-transfer"); err != nil || ok {
		t.Fatalf("owner assignment = %v, %v", ok, err)
	}
	requireError(t, r.RemoveMember(ctx, tid, owner.ID, admin.ID), tenant.ErrForbidden)
	requireError(t, r.SetMemberRole(ctx, tid, owner.ID, admin.ID, tenantperm.RoleUser), tenant.ErrForbidden)
	requireError(t, r.Delete(ctx, tid, owner.ID), tenant.ErrForbidden)
	requireError(t, r.RemoveMember(ctx, tid, user.ID, user.ID), tenant.ErrForbidden)
	requireError(t, r.SetMemberRole(ctx, tid, user.ID, admin.ID, tenantperm.RoleUser), nil)
	requireError(t, r.ReplaceMemberAuthorizers(ctx, tid, admin.ID, []string{"itest-member-transfer"}), nil)
	requireError(t, r.SetMemberRole(ctx, tid, user.ID, admin.ID, tenantperm.RoleAdmin), nil)
	if ok, err := r.HasMemberAuthorizer(ctx, tid, admin.ID, "itest-member-transfer"); err != nil || ok {
		t.Fatalf("promoted assignment = %v, %v", ok, err)
	}
	requireError(t, r.SetMemberRole(ctx, tid, user.ID, admin.ID, tenantperm.RoleUser), nil)
	requireError(t, r.ReplaceMemberAuthorizers(ctx, tid, admin.ID, []string{"itest-member-transfer"}), nil)
	requireError(t, r.RemoveMember(ctx, tid, owner.ID, admin.ID), nil)
	if ok, err := r.HasMemberAuthorizer(ctx, tid, admin.ID, "itest-member-transfer"); err != nil || ok {
		t.Fatalf("removed assignment = %v, %v", ok, err)
	}
	requireError(t, r.Leave(ctx, tid, owner.ID), nil)
	_, err = r.GetMember(ctx, tid, owner.ID)
	requireError(t, err, tenant.ErrNotMember)
}

func TestDeleteCleansTenantAndRetainsAudit(t *testing.T) {
	e := newEnv(t)
	r, ctx := e.tenants, t.Context()
	owner, user := e.newAccount(t, "0120"), e.newAccount(t, "0121")
	tid := e.createTenant(t, owner)
	e.join(t, tid, owner.ID, user, tenantperm.RoleUser)
	e.authorizer(t, tid, "itest-member-delete")
	requireError(t, r.ReplaceMemberAuthorizers(ctx, tid, user.ID, []string{"itest-member-delete"}), nil)
	requireError(t, r.Delete(ctx, tid, owner.ID), tenant.ErrTenantHasAuthorizers)
	testdb.Exec(t, e.db, `UPDATE authorizer SET tenant_id = NULL WHERE appid = ?`, "itest-member-delete")
	testdb.Exec(t, e.db, `INSERT INTO operation_log (id,tenant_id,actor_type,actor_id,action,result,created_at) VALUES (?,?,2,?,'test',1,NOW(6))`, -tid, tid, owner.ID)
	testdb.Exec(t, e.db, `INSERT INTO template_tenant (id,tenant_id,template_id,created_at,updated_at) VALUES (?,?,?,NOW(6),NOW(6))`, -tid, tid, -tid)
	requireError(t, r.Delete(ctx, tid, owner.ID), nil)
	_, err := r.Get(ctx, tid)
	requireError(t, err, tenant.ErrNotFound)
	for table, want := range map[string]int{"tenant_member": 0, "tenant_invitation": 0, "tenant_role_permission": 0, "template_tenant": 0, "member_authorizer": 0, "operation_log": 1} {
		var n int
		err := e.db.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE tenant_id = ?`, tid).Scan(&n)
		if err != nil || n != want {
			t.Errorf("%s rows = %d, %v, want %d", table, n, err, want)
		}
	}
}

func TestFormerOwnerCannotOverwritePermissions(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	former, current := e.newAccount(t, "0140"), e.newAccount(t, "0141")
	tid := e.createTenant(t, former)
	e.join(t, tid, former.ID, current, tenantperm.RoleAdmin)
	requireError(t, e.tenants.TransferOwner(ctx, tid, former.ID, current.ID), nil)
	want := []tenantperm.Key{tenantperm.MPAudit}
	requireError(t, e.tenants.ReplaceRolePermissionsAsOwner(ctx, tid, current.ID, tenantperm.RoleUser, want), nil)
	requireError(t, e.tenants.ReplaceRolePermissionsAsOwner(ctx, tid, former.ID, tenantperm.RoleUser, nil), tenant.ErrForbidden)
	got, err := e.tenants.RolePermissions(ctx, tid, tenantperm.RoleUser)
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("permissions after stale write = %v, %v", got, err)
	}
}
