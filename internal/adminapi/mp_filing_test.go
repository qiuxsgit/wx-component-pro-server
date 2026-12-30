package adminapi_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpfiling"
)

func (*fakeRegistry) MPFiling(context.Context) (adminapi.MPFilingService, error) {
	return nil, mpdev.ErrNotMiniProgram
}

type filingRegistry struct {
	*fakeRegistry
	adminapi.MPFilingService
	last    mpfiling.Scope
	actions int
}

func (r *filingRegistry) MPFiling(context.Context) (adminapi.MPFilingService, error) { return r, nil }
func (r *filingRegistry) ScopeFor(_ context.Context, s mpfiling.Scope) (mpfiling.Scope, error) {
	r.last = s
	if s.AppID == "revoked" {
		return s, mpfiling.ErrScope
	}
	if s.AppID != "" {
		s.TenantID, s.Ownership = 8, "9007199254740993"
	}
	s.Manage, s.View = true, true
	return s, nil
}
func (*filingRegistry) Application(context.Context, mpfiling.Scope, int64) (mpfiling.Progress, error) {
	return mpfiling.Progress{ID: "8", Kind: "annual", State: "authorizing", AuthURL: "https://mp.weixin.qq.com/stale"}, nil
}
func (*filingRegistry) Refresh(_ context.Context, s mpfiling.Scope) (mpfiling.Overview, error) {
	if s.AppID == "pending" {
		return mpfiling.Overview{Current: &mpfiling.Progress{ID: "8", Kind: "annual", State: "unknown"}, Warning: "暂未同步"}, nil
	}
	return mpfiling.Overview{Manage: s.Manage, View: s.View}, nil
}
func (*filingRegistry) ListMaterials(_ context.Context, s mpfiling.Scope, f mpfiling.MaterialFilter) ([]mpfiling.Material, int, error) {
	return []mpfiling.Material{{ID: "9007199254740993"}}, 3, nil
}
func (r *filingRegistry) Action(_ context.Context, s mpfiling.Scope, in mpfiling.ActionInput) (mpfiling.Progress, error) {
	r.actions++
	return mpfiling.Progress{ID: in.ID, State: "closed"}, nil
}

type filingUsers struct {
	*fakeUsers
	version int64
}

func (u *filingUsers) GetByID(context.Context, int64) (*adminuser.User, error) {
	return &adminuser.User{ID: 7, Username: "private-login", Status: 1, Role: adminuser.RoleAdmin, SessionVersion: u.version}, nil
}

func TestFilingRoutes(t *testing.T) {
	reg := &filingRegistry{fakeRegistry: &fakeRegistry{initialized: true}}
	users := &filingUsers{fakeUsers: &fakeUsers{}, version: 4}
	sessions := adminsession.NewStore(cache.NewLocal(), "test:admin-filing:", adminsession.TTLAdmin)
	sid, err := sessions.CreateAdmin(t.Context(), 7, 4)
	if err != nil {
		t.Fatal(err)
	}
	cookie := &http.Cookie{Name: adminsession.CookieAdmin, Value: sid}
	r := gin.New()
	adminapi.New(adminapi.Deps{Registry: reg, Users: users, AdminSession: sessions}).Register(r.Group("/api/admin/v1"))
	const base = "/api/admin/v1/authorizers/wx/filing"
	const library = "/api/admin/v1/tenants/8/filing-materials"
	if e := decode(t, doAnon(r, "GET", base, "")); e.Code != 401 {
		t.Fatal(e)
	}
	if w := doWithCookie(r, "DELETE", library+"/7", "", cookie); w.Code != http.StatusNotFound {
		t.Fatal(w.Body.String())
	}
	get := func(path string) envelope {
		w := doWithCookie(r, "GET", path, "", cookie)
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("sensitive response cacheable")
		}
		return decode(t, w)
	}
	for _, path := range []string{base, base + "?tenant_id=2"} {
		if e := get(path); e.SubCode != 40900 || len(e.Data) != 0 {
			t.Fatalf("wrong page read new tenant: %+v", e)
		}
	}
	e := get(base + "?tenant_id=8")
	if !strings.Contains(string(e.Data), `"ownership":"9007199254740993"`) {
		t.Fatalf("missing ownership: %s", e.Data)
	}
	if e.Code != 200 || !reg.last.Platform || reg.last.Actor != 7 || reg.last.SessionVersion != 4 || reg.last.TenantID != 0 || reg.last.AppID != "wx" || reg.last.UpdatedBy == "" || strings.Contains(reg.last.UpdatedBy, "private-login") {
		t.Fatalf("scope %+v %+v", reg.last, e)
	}
	if e := get("/api/admin/v1/authorizers/pending/filing/applications/8?tenant_id=8"); e.Code != 200 || strings.Contains(string(e.Data), "stale") || !strings.Contains(string(e.Data), `"state":"unknown"`) {
		t.Fatal("detail restored an unverified link", string(e.Data))
	}
	if e := get(library); e.Code != 200 || reg.last.TenantID != 8 || reg.last.AppID != "" || !strings.Contains(string(e.Data), `"id":"9007199254740993"`) || !strings.Contains(string(e.Data), `"delete":false`) {
		t.Fatalf("library %+v %+v", reg.last, e)
	}
	if e := get("/api/admin/v1/authorizers/revoked/filing?tenant_id=8"); e.Code != 409 || e.SubCode != 40900 {
		t.Fatal(e)
	}
	for _, extra := range []string{`"confirm":false,"evidence":"not_received"`, `"confirm":true`, `"confirm":true,"evidence":"free text"`, `"confirm":true,"evidence":"not_received"`} {
		body := `{"action":"resolve","id":"7","revision":2,` + extra + `}`
		e := decode(t, doWithCookie(r, "POST", base+"/actions?tenant_id=8", body, cookie))
		if extra == `"confirm":true,"evidence":"not_received"` {
			if e.Code != 200 || reg.actions != 1 {
				t.Fatal(e, reg.actions)
			}
		} else if e.Code != 400 || reg.actions != 0 {
			t.Fatal(e, reg.actions)
		}
	}
	users.version++
	if e := decode(t, doWithCookie(r, "GET", library, "", cookie)); e.Code != 401 {
		t.Fatal(e)
	}
}

func TestFilingMigrationBlocked(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	sessions := adminsession.NewStore(cache.NewLocal(), "test:admin-filing:", adminsession.TTLAdmin)
	sid, err := sessions.CreateAdmin(t.Context(), 7, 4)
	if err != nil {
		t.Fatal(err)
	}
	r := gin.New()
	adminapi.New(adminapi.Deps{Registry: &fakeRegistry{initialized: true}, Users: &filingUsers{version: 4}, AdminSession: sessions, Profiles: authorizer.NewRepository(db, nil)}).Register(r.Group("/api/admin/v1"))
	at := time.UnixMicro(10000)
	for _, target := range []string{"null", `"9"`} {
		m.ExpectBegin()
		if target != "null" {
			m.ExpectQuery("SELECT status FROM tenant").WithArgs(9).WillReturnRows(sqlmock.NewRows([]string{"status"}).AddRow(1))
		}
		m.ExpectQuery("SELECT tenant_id, COALESCE").WithArgs("wx", "wx").WillReturnRows(sqlmock.NewRows(strings.Fields("tenant_id stale auth_status account_type tenant_bound_at")).AddRow(8, false, 1, 2, at))
		m.ExpectQuery("FROM mp_filing_application WHERE active_appid").WithArgs("wx").WillReturnRows(sqlmock.NewRows(strings.Fields("tenant_id ownership state sending")).AddRow(8, "10000", "paying", false))
		m.ExpectRollback()
		e := decode(t, doWithCookie(r, "PUT", "/api/admin/v1/authorizers/wx/ownership", `{"tenant_id":`+target+`}`, &http.Cookie{Name: adminsession.CookieAdmin, Value: sid}))
		if e.Code != 409 || !strings.Contains(e.Message, "认证与备案") {
			t.Fatal(e)
		}
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
