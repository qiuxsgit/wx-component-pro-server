//go:build integration

package authorizer_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func TestTenantAuthorizerQueries(t *testing.T) {
	db := testdb.Open(t)
	ctx := context.Background()
	const first int64 = -4101
	const second int64 = -4102
	account := int64(44)
	repo := authorizer.NewRepository(db, nil)
	for i, row := range []struct {
		app         string
		tenant      any
		serviceType int8
	}{
		{"t4_a", first, 0}, {"t4_b", first, 2}, {"t4_other", second, 0}, {"t4_free", nil, 0},
	} {
		id := -4301 - i
		testdb.Exec(t, db, "INSERT INTO authorizer (id,appid,tenant_id,service_type,created_at,updated_at) VALUES (?,?,?,?,NOW(6),NOW(6))", id, row.app, row.tenant, row.serviceType)
		t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM authorizer WHERE id=?", id) })
	}
	for i, row := range []struct {
		tenant, account int64
		app             string
	}{
		{first, account, "t4_a"}, {second, account, "t4_b"}, {first, account + 1, "t4_b"}, {first, account, "t4_other"},
	} {
		id := -4301 - i
		testdb.Exec(t, db, "INSERT INTO member_authorizer (id,tenant_id,account_id,authorizer_appid,created_at,updated_at) VALUES (?,?,?,?,NOW(6),NOW(6))", id, row.tenant, row.account, row.app)
		t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM member_authorizer WHERE id=?", id) })
	}
	owner, err := repo.TenantOf(ctx, "t4_a")
	if err != nil || owner == nil || *owner != first {
		t.Fatalf("owned: %v %v", owner, err)
	}
	owner, err = repo.TenantOf(ctx, "t4_free")
	if err != nil || owner != nil {
		t.Fatalf("unbound: %v %v", owner, err)
	}
	_, err = repo.TenantOf(ctx, "t4_absent")
	if !errors.Is(err, authorizer.ErrNotFound) {
		t.Fatalf("absent: %v", err)
	}
	type profile struct {
		app         string
		serviceType int8
	}
	for _, tc := range []struct {
		id   *int64
		want []profile
	}{
		{nil, []profile{{"t4_a", 0}, {"t4_b", 2}}}, {&account, []profile{{"t4_a", 0}}},
	} {
		profiles, err := repo.ListProfilesForTenant(ctx, first, tc.id)
		if err != nil {
			t.Fatal(err)
		}
		var got []profile
		for _, p := range profiles {
			got = append(got, profile{p.AppID, p.ServiceType})
		}
		if !slices.Equal(got, tc.want) {
			t.Fatalf("got %v want %v", got, tc.want)
		}
	}
}
