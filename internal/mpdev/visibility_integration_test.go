//go:build integration

package mpdev_test

import (
	"errors"
	"slices"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func TestTemplatePolicyReplacement(t *testing.T) {
	db := testdb.Open(t)
	r := mpdev.NewVisibilityRepository(db, testdb.IDGen(t, db, "template_tenant", "template_visibility"))
	const template, tid int64 = -6100, -6101
	ctx := t.Context()
	testdb.Exec(t, db, "INSERT INTO tenant (id,name,owner_account_id,created_at,updated_at) VALUES (?,'visibility-test',1,NOW(6),NOW(6))", tid)
	t.Cleanup(func() {
		testdb.Exec(t, db, "DELETE FROM tenant WHERE id=?", tid)
		testdb.Exec(t, db, "DELETE FROM template_tenant WHERE template_id=?", template)
		testdb.Exec(t, db, "DELETE FROM template_visibility WHERE template_id=?", template)
	})
	check := func(visibility int, tenants []int64, visible bool) {
		t.Helper()
		m, err := r.Policies(ctx, []int64{template})
		p := m[template]
		if err != nil || p.Visibility != visibility || !slices.Equal(p.TenantIDs, tenants) || p.VisibleTo(tid) != visible {
			t.Fatalf("policy %+v err=%v", p, err)
		}
	}
	check(2, nil, false)
	if err := r.Save(ctx, template, 2, []int64{tid, tid}); err != nil {
		t.Fatal(err)
	}
	check(2, []int64{tid}, true)
	if err := r.Save(ctx, template, 2, []int64{tid - 1}); err == nil {
		t.Fatal("assigned missing tenant")
	}
	check(2, []int64{tid}, true)
	testdb.Exec(t, db, "UPDATE tenant SET status=2 WHERE id=?", tid)
	if err := r.Save(ctx, template, 2, []int64{tid}); !errors.Is(err, mpdev.ErrInvalidTemplateTenant) {
		t.Fatalf("assigned deleted tenant: %v", err)
	}
	if err := r.Save(ctx, template, 1, []int64{tid}); err != nil {
		t.Fatal(err)
	}
	check(1, nil, true)
	if err := r.Delete(ctx, template); err != nil {
		t.Fatal(err)
	}
	check(2, nil, false)
}
