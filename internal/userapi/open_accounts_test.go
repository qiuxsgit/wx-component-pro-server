package userapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/openaccount"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
	"github.com/gin-gonic/gin"
)

type openProbe struct {
	OpenAccountStore
	uid       *int64
	apps      []string
	tenant    int64
	owner     bool
	changes   []openaccount.Change
	deleteErr error
}

func (p *openProbe) ListProfilesForTenant(_ context.Context, _ int64, uid *int64) ([]authorizer.TenantSummary, error) {
	p.uid = uid
	return []authorizer.TenantSummary{{Summary: authorizer.Summary{AppID: "wxA", AuthStatus: 1, AccountType: 1}}}, nil
}

func (p *openProbe) List(_ context.Context, tid int64, apps []string, owner bool) ([]openaccount.Group, []openaccount.Relation, error) {
	p.apps, p.tenant, p.owner = apps, tid, owner
	return []openaccount.Group{{ID: 99, OpenAppID: "wxX"}}, []openaccount.Relation{{AppID: "wxA", State: "bound", OpenAppID: "wxX", Allowed: true}}, nil
}

func (p *openProbe) Resolve(_ context.Context, id string) (openaccount.Scope, error) {
	return openaccount.Scope{TenantID: 1, AppID: id, Ownership: "1"}, nil
}

func (p *openProbe) Current(context.Context, openaccount.Scope) (openaccount.Snapshot, error) {
	return openaccount.Snapshot{State: "unbound"}, nil
}

func (p *openProbe) Apply(_ context.Context, sc openaccount.Scope, in openaccount.Change) (openaccount.Snapshot, error) {
	p.changes = append(p.changes, in)
	if sc.AppID == "appid" {
		return openaccount.Snapshot{}, openaccount.ErrUpstream
	}
	if in.AuditBefore != nil {
		*in.AuditBefore = openaccount.Snapshot{State: "bound", OpenAppID: "wxX"}
	}
	return openaccount.Snapshot{State: "unbound"}, nil
}

func (p *openProbe) Rename(context.Context, int64, int64, string) error {
	return nil
}

func (p *openProbe) Delete(_ context.Context, tid, id int64) error {
	if tid != 1 || id != 99 {
		return sql.ErrNoRows
	}
	return p.deleteErr
}

func TestOpenAccountDelete(t *testing.T) {
	f := newFixture(t)
	f.router = gin.New()
	header := "1"
	f.router.Use(func(c *gin.Context) { c.Request.Header.Set("X-Workspace-Request", header) })
	scopes := &scopeData{role: tenantperm.RoleAdmin, granted: true, status: tenant.StatusActive, owner: 1}
	p := &openProbe{}
	a := New(Deps{Accounts: f.accounts, SMS: f.codes, Cache: f.cache, Sessions: usersession.NewStore(f.cache), Management: scopes, Ownership: scopes, OpenGroups: p, OpenAccounts: p, Oplog: f.logs})
	a.Register(f.router.Group("/api/v1"))
	sid := f.loginSMS(t)
	check := func(id string, code int) {
		t.Helper()
		res, _ := f.request(t, "DELETE", "/tenants/1/open-accounts/"+id, "", sid)
		if res.Code != code {
			t.Fatalf("got %+v, want %d", res, code)
		}
	}
	check("99", 403)
	scopes.role = tenantperm.RoleOwner
	header = ""
	check("99", 400)
	header = "1"
	check("98", 404)
	p.deleteErr = openaccount.ErrInUse
	check("99", 409)
	p.deleteErr = nil
	check("99", 200)
	last := f.logs.rows[len(f.logs.rows)-1]
	if last.Action != "open_account.delete" || last.Detail["group_id"] != "99" {
		t.Fatal(last)
	}
}

func TestOpenAccountScope(t *testing.T) {
	f := newFixture(t)
	f.router = gin.New()
	header, contentType := "1", "application/json"
	f.router.Use(func(c *gin.Context) {
		c.Request.Header.Set("X-Workspace-Request", header)
		c.Request.Header.Set("Content-Type", contentType)
	})
	scopes := &scopeData{role: tenantperm.RoleUser, status: tenant.StatusActive, owner: 1, assigned: true}
	p := &openProbe{}
	biz := &claimBusiness{}
	a := New(Deps{Accounts: f.accounts, SMS: f.codes, Cache: f.cache, Sessions: usersession.NewStore(f.cache), Management: scopes, Ownership: scopes, Profiles: p, OpenGroups: p, OpenAccounts: p, Oplog: f.logs, AuthFlow: biz, Claims: biz, RedirectHosts: func(context.Context) ([]string, error) { return []string{"portal.example"}, nil }})
	a.Register(f.router.Group("/api/v1"))
	sid := f.loginSMS(t)
	res, _ := f.request(t, "GET", "/tenants/1/open-accounts", "", sid)
	if res.Code != 403 || p.tenant != 0 {
		t.Fatal(res, p)
	}
	scopes.role, scopes.granted = tenantperm.RoleAdmin, true
	res, _ = f.request(t, "GET", "/tenants/1/open-accounts", "", sid)
	var data struct {
		Groups   []struct{ ID string }
		Accounts []struct {
			OpenAppID string `json:"open_appid"`
			Actions   []string
			Allowed   bool
		}
	}
	if err := json.Unmarshal(res.Data, &data); err != nil || p.uid != nil || p.owner || p.tenant != 1 || !slices.Equal(p.apps, []string{"wxA"}) || len(data.Groups) != 1 || data.Groups[0].ID != "99" || len(data.Accounts) != 1 || data.Accounts[0].OpenAppID != "wxX" || !data.Accounts[0].Allowed || !slices.Equal(data.Accounts[0].Actions, []string{"refresh"}) {
		t.Fatal(err, string(res.Data), p)
	}
	const path = "/tenants/1/authorizers/wxA/open-account/unbind"
	const body = `{"open_appid":"wxX","confirm_appid":"wxA"}`
	scopes.role, scopes.granted = tenantperm.RoleAdmin, true
	res, _ = f.request(t, "POST", path, body, sid)
	if res.Code != 403 {
		t.Fatal(res)
	}
	scopes.role = tenantperm.RoleOwner
	for _, headers := range [][2]string{{"", "application/json"}, {"1", "text/plain"}} {
		header, contentType = headers[0], headers[1]
		res, _ = f.request(t, "POST", path, body, sid)
		if res.Code != 400 || len(p.changes) != 0 {
			t.Fatal(headers, res)
		}
		res, _ = f.request(t, "PUT", "/tenants/1/open-accounts/99", `{"name":"example"}`, sid)
		if res.Code != 400 {
			t.Fatal(headers, res)
		}
	}
	header, contentType = "1", "application/json"
	res, _ = f.request(t, "POST", path, `{"open_appid":"wxX","confirm_appid":"wxa"}`, sid)
	if res.Code != 400 {
		t.Fatal(res)
	}
	scopes.owner = 2
	res, _ = f.request(t, "POST", path, body, sid)
	if res.Code != 404 || len(p.changes) != 0 {
		t.Fatal(res, p)
	}
	scopes.owner = 1
	res, _ = f.request(t, "POST", path, body, sid)
	last := f.logs.rows[len(f.logs.rows)-1]
	if res.Code != 200 || len(p.changes) != 1 || last.Detail["before_open_appid"] != "wxX" || last.Detail["after_open_appid"] != "" {
		t.Fatal(res, p, last)
	}
	res, _ = f.request(t, "GET", "/tenants/1/auth-url?redirect_uri="+url.QueryEscape("https://portal.example/r"), "", sid)
	var link struct{ URL string }
	if err := json.Unmarshal(res.Data, &link); err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(link.URL)
	redirect, _ := url.Parse(u.Query().Get("redirect_uri"))
	res, _ = f.request(t, "POST", "/tenants/1/authorizers/claim", `{"state":"`+redirect.Query().Get("state")+`","auth_code":"one"}`, sid)
	if res.Code != 200 || len(p.changes) != 2 || p.changes[1].Action != "refresh" {
		t.Fatal(res, p)
	}
	c := gin.CreateTestContextOnly(nil, f.router)
	c.Request = httptest.NewRequest("GET", "/", nil)
	if _, err := a.claimScan(c, scanAttempt{Actor: f.accounts.row.ID, Tenant: 1}, "two"); err != nil || len(p.changes) != 3 || p.changes[2].Action != "refresh" {
		t.Fatal(err, p)
	}
}

func TestOpenAccountGroups(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // sqlmock
	repo := openaccount.NewRepository(db, nil)
	visible := time.UnixMicro(200)
	hidden := time.UnixMicro(300)
	groups := func() *sqlmock.Rows {
		return sqlmock.NewRows([]string{"id", "name", "source", "target", "checked"}).
			AddRow(1, "visible", "created", "wxX", hidden).
			AddRow(2, "hidden", "manual", "wxY", hidden)
	}
	m.ExpectQuery("SELECT .*a.tenant_id=.*CAST.*IN").WithArgs(1, "wxA", "wxB").WillReturnRows(
		sqlmock.NewRows([]string{"appid", "principal", "bound", "allowed", "tenant", "ownership", "state", "target", "checked", "failed"}).
			AddRow("wxA", "a", time.UnixMicro(100), true, 1, "100", "bound", "wxX", visible, false).
			AddRow("wxB", "b", time.UnixMicro(110), true, 2, "100", "bound", "wxY", hidden, true))
	m.ExpectQuery("SELECT .* FROM open_account WHERE tenant_id=").WithArgs(1).WillReturnRows(groups())
	gs, rs, err := repo.List(t.Context(), 1, []string{"wxA", "wxB"}, false)
	if err != nil || len(gs) != 1 || gs[0].Name != "visible" || gs[0].CheckedAt != visible || len(rs) != 2 || rs[1].State != "pending" || rs[1].OpenAppID != "" || rs[1].CheckedAt != nil || rs[1].CheckFailed {
		t.Fatal(gs, rs, err)
	}
	m.ExpectQuery("SELECT .* FROM open_account WHERE tenant_id=").WithArgs(1).WillReturnRows(groups())
	gs, _, err = repo.List(t.Context(), 1, nil, true)
	if err != nil || len(gs) != 2 {
		t.Fatal(gs, err)
	}
}

func TestOpenAccountActions(t *testing.T) {
	for _, tc := range []struct {
		rights  openRights
		state   string
		allowed bool
		want    []string
	}{
		{openRights{authorize: true}, "bound", false, []string{"reauthorize"}},
		{openRights{authorize: true}, "unbound", true, []string{"refresh"}},
		{openRights{manage: true}, "unbound", true, []string{"refresh", "create", "bind"}},
		{openRights{manage: true}, "bound", true, []string{"refresh"}},
		{openRights{owner: true, manage: true}, "pending", true, []string{"refresh"}},
		{openRights{owner: true, manage: true}, "bound", true, []string{"refresh", "unbind"}},
	} {
		got := tc.rights.actions(openaccount.Relation{State: tc.state, Allowed: tc.allowed})
		if !slices.Equal(got, tc.want) {
			t.Fatal(tc, got)
		}
	}
}
