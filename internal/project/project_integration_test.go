//go:build integration

package project

import (
	"errors"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func fixture(t *testing.T) (*Store, Actor, Actor) {
	t.Helper()
	db := testdb.Open(t)
	exec := func(q string) { testdb.Exec(t, db, q) }
	exec("INSERT INTO tenant(id,name,owner_account_id,created_at,updated_at) VALUES(978654,'project',978651,NOW(),NOW())")
	t.Cleanup(func() {
		for _, table := range []string{"project_node", "project_member", "project_authorizer"} {
			exec("DELETE FROM " + table + " WHERE project_id IN (SELECT id FROM workspace_project WHERE tenant_id=978654)")
		}
		for _, table := range []string{"workspace_project", "tenant_member", "tenant_role_permission"} {
			exec("DELETE FROM " + table + " WHERE tenant_id=978654")
		}
		exec("DELETE FROM tenant WHERE id=978654")
		exec("DELETE FROM account WHERE id IN (978651,978652)")
	})
	exec("INSERT INTO account(id,phone,created_at,updated_at) VALUES(978651,'19900978651',NOW(),NOW()),(978652,'19900978652',NOW(),NOW())")
	exec("INSERT INTO tenant_member VALUES(978651,978654,978651,1,NOW(),NOW()),(978652,978654,978652,3,NOW(),NOW())")
	exec("INSERT INTO tenant_role_permission(id,tenant_id,role,permission_key,created_at,updated_at) VALUES(978652,978654,3,'project.read',NOW(),NOW())")
	return &Store{DB: db, IDs: testdb.IDGen(t, db, "workspace_project", "project_member", "project_authorizer", "project_node")}, Actor{978654, 978651}, Actor{978654, 978652}
}

func TestProjectAccessAndMoves(t *testing.T) {
	ctx := t.Context()
	s, owner, member := fixture(t)
	p := Project{Name: "下单前"}
	if err := s.Save(ctx, owner, &p); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(ctx, owner, &Project{Name: p.Name}); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if got, e := s.List(ctx, member); e != nil || len(got) != 0 {
		t.Fatal(got, e)
	}
	p.Version = 1
	p.MemberIDs = []string{"978652"}
	if err := s.Save(ctx, owner, &p); err != nil {
		t.Fatal(err)
	}
	if got, e := s.List(ctx, member); e != nil || len(got) != 1 || got[0].MemberIDs != nil {
		t.Fatal(got, e)
	}
	d := Node{Kind: "dir", Name: "需求"}
	if e := s.SaveNode(ctx, member, p.ID, &d); !errors.Is(e, tenant.ErrForbidden) {
		t.Fatal(e)
	}
	if e := s.SaveNode(ctx, owner, p.ID, &d); e != nil {
		t.Fatal(e)
	}
	text := "登录改造"
	n := Node{Kind: "text", ParentID: d.ID, Name: "需求.md", Text: &text}
	if e := s.SaveNode(ctx, owner, p.ID, &n); e != nil {
		t.Fatal(e)
	}
	if hits, e := s.Nodes(ctx, member, p.ID, "登录"); e != nil || len(hits) != 1 || hits[0].ID != n.ID {
		t.Fatal(hits, e)
	}
	old := n
	n.Name = "登录.md"
	n.Text = nil
	if e := s.SaveNode(ctx, owner, p.ID, &n); e != nil {
		t.Fatal(e)
	}
	if e := s.SaveNode(ctx, owner, p.ID, &old); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	if f, e := s.Read(ctx, member, p.ID, n.ID); e != nil || f.Text == nil || *f.Text != text {
		t.Fatal(f, e)
	}
	testdb.Exec(t, s.DB, "UPDATE tenant_member SET id=978653 WHERE id=978652")
	if _, e := s.Read(ctx, member, p.ID, n.ID); !errors.Is(e, tenant.ErrForbidden) {
		t.Fatal(e)
	}
	if e := s.DeleteNode(ctx, owner, p.ID, d.ID, d.Version); !errors.Is(e, ErrConflict) {
		t.Fatalf("stale folder deletion: %v", e)
	}
	d, err := s.Read(ctx, owner, p.ID, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	d.Name = "资料"
	if e := s.SaveNode(ctx, owner, p.ID, &d); e != nil {
		t.Fatal(e)
	}
	if e := s.DeleteNode(ctx, owner, p.ID, n.ID, n.Version); !errors.Is(e, ErrConflict) {
		t.Fatalf("path changed: %v", e)
	}
	if e := s.DeleteNode(ctx, owner, p.ID, d.ID, d.Version); e != nil {
		t.Fatal(e)
	}
	if got, e := s.Nodes(ctx, owner, p.ID, ""); e != nil || len(got) != 0 {
		t.Fatal(got, e)
	}
}

func TestPersonalTokens(t *testing.T) {
	s, owner, member := fixture(t)
	s.IDs = testdb.IDGen(t, s.DB, "project_mcp_token")
	t.Cleanup(func() { testdb.Exec(t, s.DB, "DELETE FROM project_mcp_token WHERE member_id IN (978651,978652)") })
	ctx := t.Context()
	k := Token{Name: "private", All: true}
	secret, err := s.SaveToken(ctx, member, &k)
	if err != nil {
		t.Fatal(err)
	}
	if items, e := s.Tokens(ctx, owner); e != nil || len(items) > 0 {
		t.Fatal(items, e)
	}
	k.Version = 1
	if _, e := s.SaveToken(ctx, owner, &k); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	if e := s.Revoke(ctx, owner, k.ID); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	i, e := s.Authenticate(ctx, secret)
	if e != nil || i.Actor != member || i.ID != k.ID {
		t.Fatal(e)
	}
	testdb.Exec(t, s.DB, "UPDATE account SET status=0 WHERE id=978652")
	if _, e = s.Authenticate(ctx, secret); !errors.Is(e, tenant.ErrForbidden) {
		t.Fatal(e)
	}
	testdb.Exec(t, s.DB, "UPDATE account SET status=1 WHERE id=978652")
	if e = s.Revoke(ctx, member, k.ID); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Authenticate(ctx, secret); !errors.Is(e, tenant.ErrForbidden) {
		t.Fatal(e)
	}
}
