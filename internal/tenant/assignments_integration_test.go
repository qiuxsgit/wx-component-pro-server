//go:build integration

package tenant_test

import (
	"slices"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func (e env) authorizer(t *testing.T, tid int64, appID string) {
	t.Helper()
	id, err := testdb.IDGen(t, e.db, "authorizer").Next(t.Context(), "authorizer")
	if err != nil {
		t.Fatal(err)
	}
	testdb.Exec(t, e.db, `INSERT INTO authorizer (id, appid, tenant_id, created_at, updated_at) VALUES (?, ?, ?, NOW(6), NOW(6))`, id, appID, tid)
	t.Cleanup(func() { testdb.Exec(t, e.db, `DELETE FROM authorizer WHERE id = ? AND appid = ?`, id, appID) })
}

func TestAssignmentReplacement(t *testing.T) {
	e := newEnv(t)
	r, ctx := e.tenants, t.Context()
	owner, user := e.newAccount(t, "0130"), e.newAccount(t, "0131")
	tid, other := e.createTenant(t, owner), e.createTenant(t, owner)
	e.join(t, tid, owner.ID, user, tenantperm.RoleUser)
	const a, b, c = "itest-assign-a", "itest-assign-b", "itest-assign-c"
	e.authorizer(t, tid, a)
	e.authorizer(t, tid, b)
	e.authorizer(t, other, c)
	requireError(t, r.ReplaceMemberAuthorizers(ctx, tid, user.ID, []string{a, b}), nil)
	requireError(t, r.ReplaceMemberAuthorizers(ctx, tid, user.ID, []string{b, c}), tenant.ErrInvalidAssignment)
	got, err := r.ListMemberAuthorizers(ctx, tid, user.ID)
	if err != nil || !slices.Equal(got, []string{a, b}) {
		t.Fatalf("after invalid replacement = %v, %v", got, err)
	}
	requireError(t, r.ReplaceMemberAuthorizers(ctx, tid, user.ID, []string{b}), nil)
	got, err = r.ListMemberAuthorizers(ctx, tid, user.ID)
	if err != nil || !slices.Equal(got, []string{b}) {
		t.Fatalf("replacement = %v, %v", got, err)
	}
	requireError(t, r.ReplaceMemberAuthorizers(ctx, tid, user.ID, nil), nil)
	got, err = r.ListMemberAuthorizers(ctx, tid, user.ID)
	if err != nil || len(got) != 0 {
		t.Fatalf("clear = %v, %v", got, err)
	}
	_, err = r.ListMemberAuthorizers(ctx, other, user.ID)
	requireError(t, err, tenant.ErrNotMember)
	_, err = r.ListMemberAuthorizers(ctx, tid, owner.ID)
	requireError(t, err, tenant.ErrInvalidAssignment)
	requireError(t, r.ReplaceMemberAuthorizers(ctx, tid, owner.ID, nil), tenant.ErrInvalidAssignment)
}
