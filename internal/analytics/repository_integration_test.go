//go:build integration

package analytics

import (
	"errors"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func TestSnapshotIsolationAndLastSuccess(t *testing.T) {
	db := testdb.Open(t)
	ctx := t.Context()
	const app = "analytics_fixture_1"
	const first, second int64 = -50719, -50720
	for _, id := range []int64{first, second} {
		testdb.Exec(t, db, "INSERT INTO tenant(id,name,owner_account_id,created_at,updated_at) VALUES (?,'analytics',1,NOW(6),NOW(6))", id)
		t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM tenant WHERE id=?", id) })
	}
	testdb.Exec(t, db, `INSERT INTO authorizer(id,appid,tenant_id,tenant_bound_at,authorized_at,account_type,func_ids,created_at,updated_at)
 VALUES (?,?,?,NOW(6),NOW(6),2,JSON_ARRAY(18),NOW(6),NOW(6))`, first, app, first)
	t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM authorizer WHERE appid=?", app) })
	t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM workspace_analytics_day WHERE appid=?", app) })
	repo := Repository{DB: db, IDs: testdb.IDGen(t, db, "workspace_analytics_day")}
	load := func(id int64) Account {
		t.Helper()
		accounts, err := repo.Accounts(ctx, Filter{AppID: app, TenantID: id})
		if err != nil || len(accounts) != 1 {
			t.Fatalf("accounts: %v %v", accounts, err)
		}
		if err = repo.Read(ctx, accounts, []string{"mp"}, "2026-12-01", "2026-12-01"); err != nil {
			t.Fatal(err)
		}
		return accounts[0]
	}
	a := load(first)
	day := Day{Date: "2026-12-01", Kind: "mp", State: "ok", Values: map[string]float64{"mp_visit_pv": 12}}
	if err := repo.Save(ctx, a, day); err != nil {
		t.Fatal(err)
	}
	day.State = "delayed"
	if err := repo.Save(ctx, a, day); err != nil {
		t.Fatal(err)
	}
	if got := load(first).Days; len(got) != 1 || got[0].Values["mp_visit_pv"] != 12 || !got[0].stale() || got[0].Updated.IsZero() {
		t.Fatal(got)
	}
	testdb.Exec(t, db, "UPDATE authorizer SET tenant_id=?,tenant_bound_at=NOW(6) WHERE appid=?", second, app)
	if err := repo.Save(ctx, a, day); !errors.Is(err, tenant.ErrNotFound) {
		t.Fatalf("stale result: %v", err)
	}
	b := load(second)
	if len(b.Days) > 0 {
		t.Fatal("old snapshot visible after transfer")
	}
	day.State = "ok"
	day.Values["mp_visit_pv"] = 5
	if err := repo.Save(ctx, b, day); err != nil {
		t.Fatal(err)
	}
	if got := load(second).Days; len(got) != 1 || got[0].Values["mp_visit_pv"] != 5 {
		t.Fatal(got)
	}
}
