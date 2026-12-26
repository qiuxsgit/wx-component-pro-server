//go:build integration

package mpdev_test

import (
	"errors"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func TestTemplateProjectPolicyReplacement(t *testing.T) {
	db := testdb.Open(t)
	r := mpdev.NewTemplateProjectRepository(db, testdb.IDGen(t, db, "template_project", "template_project_tenant", "template_project_assignment", "template_import"))
	const oldTemplate, tid int64 = 166100, -6101
	ctx := t.Context()
	testdb.Exec(t, db, "INSERT INTO tenant (id,name,owner_account_id,created_at,updated_at) VALUES (?,'visibility-test',1,NOW(6),NOW(6))", tid)
	testdb.Exec(t, db, "INSERT INTO template_visibility (id,template_id,visibility,created_at,updated_at) VALUES (-6100,?,1,NOW(6),NOW(6))", oldTemplate)
	t.Cleanup(func() {
		testdb.Exec(t, db, "DELETE FROM tenant WHERE id=?", tid)
		testdb.Exec(t, db, "DELETE FROM template_visibility WHERE id=-6100")
	})
	check := func(template int64, exists, visible bool) {
		t.Helper()
		policies, err := r.Policies(ctx, []int64{template})
		policy, ok := policies[template]
		if err != nil || ok != exists || policy.VisibleTo(tid) != visible {
			t.Fatalf("policy %+v err=%v for %d", policy, err, template)
		}
	}
	check(oldTemplate, false, false)
	project, err := r.Create(ctx, "test-project", 2, []int64{tid, tid}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testdb.Exec(t, db, "DELETE FROM template_project_assignment WHERE project_id=?", project.ID)
		testdb.Exec(t, db, "DELETE FROM template_project_tenant WHERE project_id=?", project.ID)
		testdb.Exec(t, db, "DELETE FROM template_project WHERE id=?", project.ID)
	})
	for _, template := range []int64{oldTemplate, 0} {
		if err := r.Assign(ctx, template, project.ID); err != nil {
			t.Fatal(err)
		}
		check(template, true, true)
	}
	if len(project.Tenants) != 1 {
		t.Fatalf("duplicate tenant assignment: %+v", project.Tenants)
	}
	if _, err := r.SaveScope(ctx, project.ID, 2, []int64{tid - 1}, nil); !errors.Is(err, mpdev.ErrInvalidTemplateTenant) {
		t.Fatalf("assigned missing tenant: %v", err)
	}
	check(oldTemplate, true, true)
	if _, err := r.SaveScope(ctx, project.ID, 2, nil, nil); err != nil {
		t.Fatal(err)
	}
	check(oldTemplate, true, false)
	check(0, true, false)
	testdb.Exec(t, db, "UPDATE tenant SET status=2 WHERE id=?", tid)
	if _, err := r.SaveScope(ctx, project.ID, 2, []int64{tid}, nil); !errors.Is(err, mpdev.ErrInvalidTemplateTenant) {
		t.Fatalf("assigned deleted tenant: %v", err)
	}
	if _, err := r.SaveScope(ctx, project.ID, 1, []int64{tid}, nil); err != nil {
		t.Fatal(err)
	}
	check(oldTemplate, true, true)
	if err := r.DeleteAssignment(ctx, oldTemplate); err != nil {
		t.Fatal(err)
	}
	check(oldTemplate, false, false)
	check(0, true, true)
}
