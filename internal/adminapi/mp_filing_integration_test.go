//go:build integration

package adminapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpfiling"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

type migratedFilingRegistry struct {
	*fakeRegistry
	service *mpfiling.Service
}

func (r migratedFilingRegistry) MPFiling(context.Context) (adminapi.MPFilingService, error) {
	return r.service, nil
}

func TestFilingStaleCreationAfterMigration(t *testing.T) {
	db := testdb.Open(t)
	ctx := t.Context()
	ids := testdb.IDGen(t, db, "admin_user", "mp_filing_application", "mp_filing_material")
	users := adminuser.NewRepository(db, ids)
	admin, err := users.Create(ctx, "filing_migration", "unused")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM admin_user WHERE id=?", admin.ID) })
	testdb.Exec(t, db, "INSERT INTO tenant(id,name,owner_account_id,created_at,updated_at) VALUES(946011,'A',946011,NOW(6),NOW(6)),(946012,'B',946012,NOW(6),NOW(6))")
	t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM tenant WHERE id IN (946011,946012)") })
	testdb.Exec(t, db, "INSERT INTO authorizer(id,appid,account_type,tenant_id,tenant_bound_at,func_ids,created_at,updated_at) VALUES(-946011,'filing_migration',2,946011,NOW(6),'[18]',NOW(6),NOW(6))")
	t.Cleanup(func() {
		testdb.Exec(t, db, "DELETE FROM mp_filing_application WHERE appid='filing_migration'")
		testdb.Exec(t, db, "DELETE FROM mp_filing_material WHERE tenant_id IN (946011,946012)")
		testdb.Exec(t, db, "DELETE FROM authorizer WHERE id=-946011")
	})
	box, err := secretbox.New(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	lib := mpfiling.NewMaterialLibrary(mpfiling.NewRepository(db, ids, box), nil)
	svc := mpfiling.NewService(lib, nil, func(context.Context, string) (string, error) { return "", mpfiling.ErrWeChat }, func(context.Context) (string, error) { return "", nil })
	sessions := adminsession.NewStore(cache.NewLocal(), "test:filing-migration:", adminsession.TTLAdmin)
	sid, err := sessions.CreateAdmin(ctx, admin.ID, admin.SessionVersion)
	if err != nil {
		t.Fatal(err)
	}
	cookie := &http.Cookie{Name: adminsession.CookieAdmin, Value: sid}
	r := gin.New()
	adminapi.New(adminapi.Deps{Registry: migratedFilingRegistry{&fakeRegistry{initialized: true}, svc}, Users: users, AdminSession: sessions}).Register(r.Group("/api/admin/v1"))
	const base = "/api/admin/v1/authorizers/filing_migration/filing"
	version := func(tid string) string {
		t.Helper()
		e := decode(t, doWithCookie(r, "GET", base+"?tenant_id="+tid, "", cookie))
		var page struct{ Ownership string }
		if e.Code != 200 || json.Unmarshal(e.Data, &page) != nil || page.Ownership == "" {
			t.Fatalf("missing page ownership: %+v", e)
		}
		return page.Ownership
	}
	old := version("946011")
	b := int64(946012)
	if _, err := authorizer.NewRepository(db, ids).MoveOwnership(ctx, "filing_migration", &b); err != nil {
		t.Fatal(err)
	}
	if e := decode(t, doWithCookie(r, "GET", base+"?tenant_id=946011", "", cookie)); e.SubCode != 40900 || len(e.Data) != 0 {
		t.Fatal(e)
	}
	save := func(tid, ownership string) envelope {
		body := `{"kind":"auth","step":2,"id":"","revision":0,"ownership":"` + ownership + `","form":{"auth_data":{"contact_info":{"name":"测试","mobile":"13800000000","email":"demo@example.org"}}}}`
		return decode(t, doWithCookie(r, "POST", base+"/draft?tenant_id="+tid, body, cookie))
	}
	for _, tid := range []string{"946011", "946012"} {
		if e := save(tid, old); e.SubCode != 40900 {
			t.Fatal(e)
		}
	}
	count := func(want int) {
		t.Helper()
		for _, table := range []string{"mp_filing_application", "mp_filing_material"} {
			var n int
			if err := db.QueryRow("SELECT COUNT(*) FROM " + table + " WHERE tenant_id=946012").Scan(&n); err != nil || n != want {
				t.Fatalf("%s count=%d want=%d err=%v", table, n, want, err)
			}
		}
	}
	count(0)
	if e := save("946012", version("946012")); e.Code != 200 {
		t.Fatal(e)
	}
	count(1)
}
