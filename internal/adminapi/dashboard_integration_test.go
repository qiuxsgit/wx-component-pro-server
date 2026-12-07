//go:build integration

package adminapi

import (
	"context"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func TestDashboardReadsTotalsAndHistoricalTrends(t *testing.T) {
	db := testdb.Open(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC)
	first := time.Date(2026, 12, 6, 15, 59, 59, 999999000, time.UTC).In(time.Local)
	second := first.Add(time.Microsecond)
	before, err := readDashboard(ctx, db, now, 7)
	if err != nil {
		t.Fatal(err)
	}

	const id = -84551
	t.Cleanup(func() {
		testdb.Exec(t, db, "DELETE FROM authorizer_token WHERE id = ?", id)
		testdb.Exec(t, db, "DELETE FROM authorizer WHERE id BETWEEN ? AND ?", id-4, id)
		testdb.Exec(t, db, "DELETE FROM tenant WHERE id IN (?, ?)", id, id-1)
		testdb.Exec(t, db, "DELETE FROM account WHERE id IN (?, ?)", id, id-1)
	})
	testdb.Exec(t, db, `INSERT INTO account (id,phone,status,created_at,updated_at)
		VALUES (?, '19984551000',0,?,?), (?, '19984551001',1,?,?)`, id, first, first, id-1, second, second)
	testdb.Exec(t, db, `INSERT INTO tenant (id,name,identifier,owner_account_id,status,created_at,updated_at)
		VALUES (?, 'dashboard-live','dashboard-live',?,1,?,?), (?, 'dashboard-deleted','dashboard-deleted',?,2,?,?)`,
		id, id, first, first, id-1, id, second, second)
	profiles := []struct {
		appid       string
		accountType int
		status      int
		info        string
	}{
		{"dashboard-game", 2, 1, `{"MiniProgramInfo":{"categories":[{"first":"游戏"}]}}`},
		{"dashboard-service", 1, 1, `{"service_type_info":{"id":2}}`},
		{"dashboard-sub", 1, 1, `{"service_type_info":{"id":0}}`},
		{"dashboard-unknown", 2, 1, `{"MiniProgramInfo":{}}`},
		{"dashboard-revoked", 2, 0, `{"MiniProgramInfo":{"categories":[{"first":"工具"}]}}`},
	}
	for i, profile := range profiles {
		testdb.Exec(t, db, `INSERT INTO authorizer (id,appid,account_type,auth_status,raw_info,authorized_at,created_at,updated_at)
			VALUES (?,?,?,?,?,?,?,?)`, id-i, profile.appid, profile.accountType, profile.status, profile.info, second, first, second)
	}
	testdb.Exec(t, db, `INSERT INTO authorizer_token (id,authorizer_appid,refresh_token,created_at,updated_at)
		VALUES (?,'dashboard-revoked','test',?,?)`, id, first, second)

	got, err := readDashboard(ctx, db, now, 7)
	if err != nil {
		t.Fatal(err)
	}
	if got.Totals.Users != before.Totals.Users+2 || got.Totals.Workspaces != before.Totals.Workspaces+1 || got.Totals.Authorizers != before.Totals.Authorizers+4 {
		t.Fatalf("totals before %+v, after %+v", before.Totals, got.Totals)
	}
	types := got.AccountTypes
	if types.MiniGames != before.AccountTypes.MiniGames+1 ||
		types.OfficialAccounts != before.AccountTypes.OfficialAccounts+1 ||
		types.ServiceAccounts != before.AccountTypes.ServiceAccounts+1 ||
		types.Unknown != before.AccountTypes.Unknown+1 || types.MiniPrograms != before.AccountTypes.MiniPrograms {
		t.Fatalf("types before %+v, after %+v", before.AccountTypes, types)
	}
	if day := got.Series[5]; day.Users != before.Series[5].Users+1 || day.Workspaces != before.Series[5].Workspaces+1 || day.Authorizers != before.Series[5].Authorizers+1 {
		t.Fatalf("pre-midnight trend %+v, before %+v", day, before.Series[5])
	}
	if day := got.Series[6]; day.Users != before.Series[6].Users+1 || day.Workspaces != before.Series[6].Workspaces+1 || day.Authorizers != before.Series[6].Authorizers {
		t.Fatalf("post-midnight trend %+v, before %+v", day, before.Series[6])
	}
}
