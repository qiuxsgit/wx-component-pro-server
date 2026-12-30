package userapi

import (
	"context"
	"encoding/json"
	"html"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpregistration"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
)

type registrationProbe struct {
	RegistrationService
	calls         int
	cancelled     int64
	listActor     mpregistration.Actor
	filter        mpregistration.Filter
	limit, offset int
}

func (p *registrationProbe) Search(_ context.Context, actor mpregistration.Actor, filter mpregistration.Filter) ([]mpregistration.Attempt, int64, error) {
	p.filter = filter
	p.listActor, p.limit, p.offset = actor, filter.Limit, filter.Offset
	return []mpregistration.Attempt{{ID: 9007199254740993}}, 12, nil
}

func TestRegistrationListScopeAndPagination(t *testing.T) {
	f := newFixture(t)
	f.router = gin.New()
	scopes := &scopeData{role: tenantperm.RoleOwner, status: tenant.StatusActive}
	probe := &registrationProbe{}
	New(Deps{Accounts: f.accounts, SMS: f.codes, Cache: f.cache, Sessions: usersession.NewStore(f.cache),
		Management: scopes, Registration: probe, Oplog: f.logs}).Register(f.router.Group("/api/v1"))
	sid := f.loginSMS(t)
	const path = "/tenants/1/mini-program-registrations"
	denied, _ := f.request(t, "GET", path, "", nil)
	if denied.SubCode != 40101 {
		t.Fatalf("signed out: %+v", denied)
	}
	scopes.role = tenantperm.RoleUser
	denied, _ = f.request(t, "GET", path, "", sid)
	if denied.SubCode != 40301 {
		t.Fatalf("missing permission: %+v", denied)
	}
	scopes.role = tenantperm.RoleOwner
	for _, query := range []string{"?limit=0", "?limit=101", "?offset=-1", "?offset=no", "?kind=invalid", "?status=invalid"} {
		bad, _ := f.request(t, "GET", path+query, "", sid)
		if bad.Code != 400 || probe.listActor.AccountID != 0 {
			t.Fatalf("bad pagination %q: %+v, actor=%+v", query, bad, probe.listActor)
		}
	}
	accepted, _ := f.request(t, "GET", path, "", sid)
	if accepted.Code != 200 || probe.limit != 10 || probe.offset != 0 {
		t.Fatalf("default page: %+v, %d/%d", accepted, probe.limit, probe.offset)
	}
	accepted, _ = f.request(t, "GET", path+"?limit=2&offset=10", "", sid)
	if accepted.Code != 200 || probe.listActor.TenantID != 1 || probe.listActor.AccountID == 0 || probe.limit != 2 || probe.offset != 10 {
		t.Fatalf("explicit page: %+v, actor=%+v, %d/%d", accepted, probe.listActor, probe.limit, probe.offset)
	}
	var page struct {
		Items []struct{ ID string } `json:"items"`
		Total int                   `json:"total"`
	}
	if err := json.Unmarshal(accepted.Data, &page); err != nil || page.Total != 12 || len(page.Items) != 1 || page.Items[0].ID != "9007199254740993" {
		t.Fatalf("page=%+v err=%v", page, err)
	}
}

func (p *registrationProbe) Confirm(ctx context.Context, actor mpregistration.Actor, id int64, state, ticket, requestID string, recheck func(context.Context) error) (mpregistration.Attempt, error) {
	p.calls++
	if err := recheck(ctx); err != nil {
		return mpregistration.Attempt{}, err
	}
	if id != 8 || actor.TenantID != 1 || actor.AccountID == 0 || state != "state" || ticket != "ticket" {
		return mpregistration.Attempt{}, mpregistration.ErrState
	}
	return mpregistration.Attempt{ID: id, Status: mpregistration.Partial, AppID: "wxnew", SourceAppID: "wxsource"}, nil
}

func TestRegistrationConfirmScope(t *testing.T) {
	f := newFixture(t)
	f.router = gin.New()
	scopes := &scopeData{role: tenantperm.RoleOwner, status: tenant.StatusActive}
	probe := &registrationProbe{}
	New(Deps{Accounts: f.accounts, SMS: f.codes, Cache: f.cache, Sessions: usersession.NewStore(f.cache),
		Management: scopes, Registration: probe, Oplog: f.logs}).Register(f.router.Group("/api/v1"))
	sid := f.loginSMS(t)
	const confirm = "/tenants/1/mini-program-registrations/8/confirm"
	const body = `{"state":"state","ticket":"ticket"}`
	denied, _ := f.request(t, "POST", confirm, body, nil)
	if denied.SubCode != 40101 {
		t.Fatal(denied)
	}
	scopes.role = tenantperm.RoleUser
	denied, _ = f.request(t, "POST", confirm, body, sid)
	if denied.SubCode != 40301 {
		t.Fatal(denied)
	}
	scopes.role, scopes.status = tenantperm.RoleOwner, tenant.StatusDisabled
	denied, _ = f.request(t, "POST", confirm, body, sid)
	if denied.SubCode != 40302 || probe.calls != 0 {
		t.Fatal(denied, probe.calls)
	}
	scopes.status = tenant.StatusActive
	accepted, _ := f.request(t, "POST", confirm, body, sid)
	if accepted.Code != 200 || probe.calls != 1 {
		t.Fatal(accepted, probe.calls)
	}
	audit := f.logs.rows[len(f.logs.rows)-1]
	if audit.Action != "mp.registration.confirm" || audit.Target.AppID != "wxsource" ||
		audit.Detail["status"] != mpregistration.Partial || audit.Detail["attempt_id"] != "8" {
		t.Fatalf("registration audit: %+v", audit)
	}
}

type registrationPermissions struct {
	*scopeData
	allowed tenantperm.Key
}

func (s *registrationPermissions) HasPermission(_ context.Context, _ int64, _ tenantperm.Role, k tenantperm.Key) (bool, error) {
	return k == s.allowed, nil
}

func TestRegistrationPermissionStandalone(t *testing.T) {
	f := newFixture(t)
	f.router = gin.New()
	scopes := &registrationPermissions{scopeData: &scopeData{role: tenantperm.RoleAdmin, status: tenant.StatusActive}, allowed: tenantperm.AuthorizerAuthorize}
	probe := &registrationProbe{}
	New(Deps{Accounts: f.accounts, SMS: f.codes, Cache: f.cache, Sessions: usersession.NewStore(f.cache), Management: scopes, Registration: probe, Oplog: f.logs, OpenAccounts: &openProbe{}}).Register(f.router.Group("/api/v1"))
	sid := f.loginSMS(t)
	const path = "/tenants/1/mini-program-registrations"
	for _, p := range []string{path, path + "/latest", path + "/8", "/tenants/1/mini-program-registration-sources", "/tenants/1/open-accounts"} {
		if res, _ := f.request(t, "GET", p, "", sid); res.SubCode != 40301 {
			t.Fatal(p, res)
		}
	}
	for _, p := range []string{"", "/8/confirm", "/8/cancel", "/8/refresh", "/8/resume"} {
		if res, _ := f.request(t, "POST", path+p, "{}", sid); res.SubCode != 40301 {
			t.Fatal(p, res)
		}
	}
	scopes.allowed = tenantperm.MPRegistrationManage
	if res, _ := f.request(t, "GET", path+"?kind=personal&keyword=abc&status=authorize_existing", "", sid); res.Code != 200 || probe.filter.Kind != "personal" || probe.filter.Keyword != "abc" || probe.filter.Status != "authorize_existing" {
		t.Fatal(res, probe)
	}
	if res, _ := f.request(t, "POST", path, `{"kind":"personal","wxuser":"myuser"}`, sid); res.Code != 400 {
		t.Fatal(res)
	}
	if res, _ := f.request(t, "GET", "/tenants/1/auth-url", "", sid); res.SubCode != 40301 {
		t.Fatal(res)
	}
}

func (p *registrationProbe) Start(ctx context.Context, actor mpregistration.Actor, app, origin string, ack int64) (mpregistration.StartResult, error) {
	if app == "invalid" {
		return mpregistration.StartResult{Attempt: &mpregistration.Attempt{ID: 9}, URL: "malformed"}, nil
	}
	if app == "other" {
		return mpregistration.StartResult{}, mpregistration.ErrConflict
	}
	if app != "wxsource" || origin != "https://console.example" || ack != 9007199254740993 {
		return mpregistration.StartResult{}, mpregistration.ErrInvalid
	}
	a, err := p.Get(ctx, actor, 8)
	return mpregistration.StartResult{Attempt: &a, URL: "https://mp.weixin.qq.com/cgi-bin/fastregisterauth?appid=wxsource&redirect_uri=" + url.QueryEscape(origin+"/tenants/1/mini-program-registration/8?state=state")}, err
}

func (p *registrationProbe) Get(_ context.Context, actor mpregistration.Actor, id int64) (mpregistration.Attempt, error) {
	if id != 8 || actor.TenantID != 1 || actor.Platform {
		return mpregistration.Attempt{}, mpregistration.ErrNotFound
	}
	return mpregistration.Attempt{ID: id, Kind: mpregistration.Official, SourceAppID: "wxsource", Status: mpregistration.Awaiting, ExpiresAt: time.Now().Add(time.Minute)}, nil
}

func (p *registrationProbe) Cancel(_ context.Context, _ mpregistration.Actor, id int64) (mpregistration.Attempt, error) {
	p.cancelled = id
	return mpregistration.Attempt{ID: id, Status: mpregistration.Cancelled}, nil
}

func TestRegistrationBridgeHTTP(t *testing.T) {
	f := newFixture(t)
	f.router = gin.New()
	f.router.Use(func(c *gin.Context) { c.Request.Header.Set("X-Workspace-Request", "1") })
	scopes := &registrationPermissions{scopeData: &scopeData{role: tenantperm.RoleAdmin, status: tenant.StatusActive}, allowed: tenantperm.MPRegistrationManage}
	probe := &registrationProbe{}
	box, err := secretbox.New(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	bridge := mpregistration.NewBridge(f.cache, box, func(context.Context) (platformsetting.ConsoleOrigins, error) {
		return platformsetting.ConsoleOrigins{Console: "https://console.example"}, nil
	})
	New(Deps{Accounts: f.accounts, SMS: f.codes, Cache: f.cache, Sessions: usersession.NewStore(f.cache), Management: scopes, Registration: probe, RegistrationBridge: bridge, Oplog: f.logs}).Register(f.router.Group("/api/v1"))
	sid := f.loginSMS(t)
	const path = "/tenants/1/mini-program-registrations"
	if res, _ := f.request(t, "POST", path, `{"source_appid":"invalid"}`, sid); res.Code != 400 || probe.cancelled != 9 {
		t.Fatal(res, probe)
	}
	if res, _ := f.request(t, "POST", path, `{"kind":"official","source_appid":"other"}`, sid); res.Code != 409 || strings.Contains(string(res.Data), "attempt_id") {
		t.Fatal(res)
	}
	res, _ := f.request(t, "POST", path, `{"kind":"official","source_appid":"wxsource","return_origin":"https://other.example","acknowledge_attempt_id":"9007199254740993"}`, sid)
	var start mpregistration.StartResult
	if err = json.Unmarshal(res.Data, &start); err != nil || !strings.HasPrefix(start.URL, "https://console.example"+mpregistration.LaunchPath+"?state=") {
		t.Fatal(err, res)
	}
	visit := func(link string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, httptest.NewRequest("GET", link, nil))
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal(w.Header())
		}
		return w
	}
	page := visit(start.URL)
	_, link, _ := strings.Cut(page.Body.String(), `href="`)
	link, _, _ = strings.Cut(link, `"`)
	wx, err := url.Parse(html.UnescapeString(link))
	if err != nil || wx.Host != "mp.weixin.qq.com" || page.Header().Get("Referrer-Policy") != "strict-origin" {
		t.Fatal(err, page.Body)
	}
	callback := wx.Query().Get("redirect_uri") + "&ticket=ticket"
	for _, outcome := range []string{"received", "failed"} {
		w := visit(callback)
		if w.Code != 303 || w.Header().Get("Location") != mpregistration.ReturnPath+"?result="+outcome || w.Header().Get("Referrer-Policy") != "no-referrer" || strings.Contains(w.Body.String(), "ticket") {
			t.Fatal(w.Header(), w.Body)
		}
	}
	scopes.allowed = tenantperm.AuthorizerAuthorize
	if res, _ = f.request(t, "POST", path+"/8/resume", "", sid); res.Code != 403 || probe.calls != 0 {
		t.Fatal(res)
	}
	scopes.allowed = tenantperm.MPRegistrationManage
	res, _ = f.request(t, "GET", path+"/8", "", sid)
	if !strings.Contains(string(res.Data), `"can_resume":true`) || strings.Contains(string(res.Data), "ticket") {
		t.Fatal(res)
	}
	for _, want := range []int{200, 400} {
		if res, _ = f.request(t, "POST", path+"/8/resume", "", sid); res.Code != want || probe.calls != 1 {
			t.Fatal(res, probe)
		}
	}
	audit, err := json.Marshal(f.logs.rows)
	if err != nil || strings.Contains(string(audit), "ticket") || strings.Contains(string(audit), "redirect_uri") {
		t.Fatal(err, string(audit))
	}
}
