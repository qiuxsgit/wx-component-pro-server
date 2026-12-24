//go:build integration

package project

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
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

func TestNodeDropOrder(t *testing.T) {
	ctx := t.Context()
	s, owner, _ := fixture(t)
	p := Project{Name: "排序"}
	if err := s.Save(ctx, owner, &p); err != nil {
		t.Fatal(err)
	}
	create := func(name, kind string, parent int64) Node {
		t.Helper()
		n := Node{Name: name, Kind: kind, ParentID: parent}
		if err := s.SaveNode(ctx, owner, p.ID, &n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	order := func(parent int64, want ...string) {
		t.Helper()
		nodes, err := s.Nodes(ctx, owner, p.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, n := range nodes {
			if n.ParentID == parent {
				got = append(got, n.Name)
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v want %v", got, want)
		}
	}
	drop := func(n *Node, anchor Node, side string) error {
		t.Helper()
		raw := fmt.Sprintf(`{"position":{"id":"%d","version":%d,"side":%q}}`, anchor.ID, anchor.Version, side)
		if err := json.Unmarshal([]byte(raw), n); err != nil {
			t.Fatal(err)
		}
		return s.SaveNode(ctx, owner, p.ID, n)
	}
	folder := create("folder", "dir", 0)
	c := create("c.md", "text", folder.ID)
	a := create("a.md", "text", folder.ID)
	b := create("b.md", "text", folder.ID)
	order(folder.ID, "a.md", "b.md", "c.md")
	old := c
	if err := drop(&c, a, "before"); err != nil {
		t.Fatal(err)
	}
	order(folder.ID, "c.md", "a.md", "b.md")
	if err := drop(&b, old, "after"); !errors.Is(err, ErrConflict) {
		t.Fatal("stale anchor", err)
	}
	if err := drop(&b, c, "after"); err != nil {
		t.Fatal(err)
	}
	order(folder.ID, "c.md", "b.md", "a.md")
	root := create("root.md", "text", 0)
	if err := drop(&root, a, "after"); err == nil {
		t.Fatal("accepted anchor from another directory")
	}
	root.ParentID = folder.ID
	if err := drop(&root, b, "before"); err != nil {
		t.Fatal(err)
	}
	order(folder.ID, "c.md", "root.md", "b.md", "a.md")
	order(0, "folder")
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
	s.IDs = testdb.IDGen(t, s.DB, "project_mcp_token", "mcp_project_grant", "mcp_function_grant")
	t.Cleanup(func() {
		testdb.Exec(t, s.DB, "DELETE FROM mcp_project_grant WHERE token_id IN (SELECT id FROM project_mcp_token WHERE member_id IN (978651,978652))")
		testdb.Exec(t, s.DB, "DELETE FROM mcp_function_grant WHERE token_kind='personal' AND token_id IN (SELECT id FROM project_mcp_token WHERE member_id IN (978651,978652))")
		testdb.Exec(t, s.DB, "DELETE FROM project_mcp_token WHERE member_id IN (978651,978652)")
	})
	ctx := t.Context()
	k := Token{Name: "private", All: true, Grants: []string{"project.read"}}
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

func TestProfileAccessAndVersion(t *testing.T) {
	s, owner, member := fixture(t)
	ctx := t.Context()
	p := Project{Name: "项目", Description: "简介"}
	if err := s.Save(ctx, owner, &p); err != nil {
		t.Fatal(err)
	}
	read := func(a Actor) Profile {
		t.Helper()
		got, err := s.ReadProfile(ctx, a, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := read(owner); got.ProjectID != p.ID || got.Version != 1 || len(got.NonEmpty()) != 0 {
		t.Fatal(got)
	}
	changes := map[string]string{"brand_tone": "平实", "core_features": "发布"}
	denied := func(a Actor) {
		t.Helper()
		if _, err := s.ReadProfile(ctx, a, p.ID); !errors.Is(err, tenant.ErrForbidden) {
			t.Fatal(err)
		}
		if _, err := s.UpdateProfile(ctx, a, p.ID, 1, changes); !errors.Is(err, tenant.ErrForbidden) {
			t.Fatal(err)
		}
	}
	testdb.Exec(t, s.DB, "INSERT INTO project_authorizer(id,project_id,appid) VALUES (978654,?,'wxprofile')", p.ID)
	testdb.Exec(t, s.DB, "INSERT INTO member_authorizer VALUES (978654,978654,978652,'wxprofile',NOW(),NOW())")
	t.Cleanup(func() { testdb.Exec(t, s.DB, "DELETE FROM member_authorizer WHERE id=978654") })
	denied(member)
	denied(Actor{owner.TenantID + 1, owner.UserID})
	p.Version = 1
	p.MemberIDs = []string{"978652"}
	if err := s.Assign(ctx, owner, &p); err != nil {
		t.Fatal(err)
	}
	if got := read(member); got.Version != 2 {
		t.Fatal(got)
	}
	if _, err := s.UpdateProfile(ctx, member, p.ID, 2, changes); !errors.Is(err, tenant.ErrForbidden) {
		t.Fatal(err)
	}
	testdb.Exec(t, s.DB, "INSERT INTO tenant_role_permission(id,tenant_id,role,permission_key,created_at,updated_at) VALUES(978653,978654,3,'project.edit',NOW(),NOW())")
	for _, bad := range []map[string]string{nil, {"name": "bad"}, {"brand_tone": strings.Repeat("🌲", 4001)}} {
		if _, err := s.UpdateProfile(ctx, member, p.ID, 2, bad); !errors.Is(err, ErrInput) {
			t.Fatal(err)
		}
	}
	if v, err := s.UpdateProfile(ctx, member, p.ID, 2, changes); err != nil || v != 3 {
		t.Fatal(v, err)
	}
	p.Version = 2
	p.MemberIDs = nil
	p.Description = "新简介"
	if err := s.Save(ctx, owner, &p); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	p.Version = 3
	if err := s.Save(ctx, owner, &p); err != nil {
		t.Fatal(err)
	}
	if got := read(owner); got.Version != 4 || !maps.Equal(got.NonEmpty(), changes) {
		t.Fatal(got)
	}
	if _, err := s.UpdateProfile(ctx, owner, p.ID, 4, map[string]string{"core_features": "", "target_users": "运动员"}); err != nil {
		t.Fatal(err)
	}
	if got := read(member); got.Version != 5 || !maps.Equal(got.NonEmpty(), map[string]string{"brand_tone": "平实", "target_users": "运动员"}) {
		t.Fatal(got)
	}
	if items, err := s.List(ctx, owner); err != nil || len(items) != 1 || items[0].Description != p.Description || items[0].Version != 5 {
		t.Fatal(items, err)
	}
	testdb.Exec(t, s.DB, "DELETE FROM tenant_role_permission WHERE id=978652")
	denied(member)
	testdb.Exec(t, s.DB, "INSERT INTO tenant_role_permission(id,tenant_id,role,permission_key,created_at,updated_at) VALUES(978652,978654,3,'project.read',NOW(),NOW())")
	testdb.Exec(t, s.DB, "UPDATE tenant_member SET id=978653 WHERE id=978652")
	denied(member)
}

func TestProfileAuditRollbackAndConcurrentWrites(t *testing.T) {
	s, owner, _ := fixture(t)
	ctx := t.Context()
	p := Project{Name: "项目"}
	if err := s.Save(ctx, owner, &p); err != nil {
		t.Fatal(err)
	}
	reject := errors.New("audit failed")
	s.AuditWrite = func(context.Context, *sql.Tx) error { return reject }
	update := func(text string) error {
		_, err := s.UpdateProfile(ctx, owner, p.ID, 1, map[string]string{"positioning": text})
		return err
	}
	if err := update("失败"); !errors.Is(err, reject) {
		t.Fatal(err)
	}
	s.AuditWrite = nil
	res := make(chan error, 2)
	for _, text := range []string{"窗口一", "窗口二"} {
		go func() { res <- update(text) }()
	}
	a, b := <-res, <-res
	if a != nil {
		a, b = b, a
	}
	if a != nil || !errors.Is(b, ErrConflict) {
		t.Fatal(a, b)
	}
	if got, err := s.ReadProfile(ctx, owner, p.ID); err != nil || got.Version != 2 || !strings.HasPrefix(got.Positioning, "窗口") {
		t.Fatal(got, err)
	}
}
