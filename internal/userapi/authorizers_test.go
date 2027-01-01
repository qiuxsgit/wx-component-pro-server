package userapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/analytics"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/dispatch"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpversion"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tokenaudit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func TestRegisteredAuthorizerScopes(t *testing.T) {
	f := newFixture(t)
	scopes := &scopeData{}
	a := New(Deps{Accounts: f.accounts, SMS: f.codes, Sessions: usersession.NewStore(f.cache), Management: scopes, Ownership: scopes})
	f.router = gin.New()
	a.Register(f.router.Group("/api/v1"))
	cookie := f.loginSMS(t)
	prefix := "/tenants/:tid/authorizers/:appid"
	required := map[string]tenantperm.Key{
		"GET /oa/basic-info":             PermMember,
		"POST /oa/basic-info/avatar":     "oa.profile.manage",
		"POST /oa/basic-info/signature":  "oa.profile.manage",
		"GET /filing":                    PermMember,
		"GET /filing/options":            tenantperm.MPFilingManage,
		"GET /filing/applications/:id":   PermMember,
		"POST /filing/refresh":           PermMember,
		"POST /filing/actions":           tenantperm.MPFilingManage,
		"POST /filing/draft":             tenantperm.MPFilingManage,
		"DELETE /filing/draft/:id":       tenantperm.MPFilingManage,
		"POST /filing/upload-token":      tenantperm.MPFilingManage,
		"POST /filing/upload-confirm":    tenantperm.MPFilingManage,
		"POST /import-and-commit":        tenantperm.MPCodeCommit,
		"GET /template-drafts":           tenantperm.MPCodeCommit,
		"POST /profile/refresh":          tenantperm.AuthorizerAuthorize,
		"PUT /versions/:id/auto-release": tenantperm.MPRelease,
		"POST /commit":                   tenantperm.MPCodeCommit,
		"DELETE /ownership":              tenantperm.AuthorizerUnbind, "GET ": PermMember, "GET /funcinfo": PermMember, "GET /slots": PermMember,
		"GET /versions": PermMember, "GET /audits": PermMember, "GET /history-versions": PermMember,
		"GET /versions/:id/audits/:audit_id/screenshots":                  PermMember,
		"POST /versions/:id/audits/:audit_id/screenshots/ensure":          PermMember,
		"POST /versions/:id/audits/:audit_id/screenshots/:position/retry": PermMember,
		"GET /qrcode":   PermMember,
		"GET /privacy":  PermMember,
		"POST /privacy": "mp.privacy.manage", "POST /privacy/file": "mp.privacy.manage",
		"GET /categories": PermMember, "GET /categories/options": PermMember, "GET /categories/audit": PermMember,
		"POST /categories/add": "mp.category.manage", "POST /categories/modify": "mp.category.manage",
		"POST /categories/delete": "mp.category.manage", "POST /categories/file": "mp.category.manage",
		"GET /endpoint": tenantperm.DispatchManage, "POST /audit": tenantperm.MPAudit,
		"DELETE /audit": tenantperm.MPAudit, "POST /sync": tenantperm.MPAudit,
		"POST /release": tenantperm.MPRelease, "POST /revert": tenantperm.MPRelease,
		"PUT /endpoint": tenantperm.DispatchManage, "DELETE /endpoint": tenantperm.DispatchManage,
		"POST /endpoint/secret": tenantperm.DispatchManage, "POST /token/refresh": tenantperm.TokenRefresh,
	}
	for _, r := range a.routes {
		if !strings.Contains(r.Path, ":appid") {
			continue
		}
		key := r.Method + " " + strings.TrimPrefix(r.Path, prefix)
		if strings.HasSuffix(r.Path, "/domain") {
			t.Errorf("provider settings exposed to tenant: %s", key)
		}
		if perm, ok := required[key]; ok {
			if perm != r.Perm {
				t.Errorf("%s permission = %s, want %s", key, r.Perm, perm)
			}
			delete(required, key)
		}
		path := strings.NewReplacer(":tid", "1", ":appid", "wx", ":id", "99").Replace(r.Path)
		disabled := f.loginSMS(t)
		f.accounts.row.Status = account.StatusDisabled
		scopes.calls = nil
		denied, _ := f.request(t, r.Method, path, "", disabled)
		if denied.SubCode != 40101 || len(scopes.calls) != 0 {
			t.Fatalf("%s disabled account: %+v calls=%v", key, denied, scopes.calls)
		}
		f.accounts.row.Status = account.StatusActive
		for _, tc := range []struct {
			role   tenantperm.Role
			status tenant.Status
			owner  int64
			want   int
		}{
			{tenantperm.RoleOwner, tenant.StatusActive, 2, 40401},
			{0, tenant.StatusDisabled, 1, 40401},
			{tenantperm.RoleAdmin, tenant.StatusDisabled, 1, 40302},
			{tenantperm.RoleUser, tenant.StatusActive, 1, 40401},
		} {
			*scopes = scopeData{role: tc.role, status: tc.status, owner: tc.owner, granted: true}
			res, _ := f.request(t, r.Method, path, "", cookie)
			if res.SubCode != tc.want {
				t.Fatalf("%s %+v: got %+v", key, tc, res)
			}
		}
		if r.Perm != PermMember && r.Perm != PermCustom {
			*scopes = scopeData{role: tenantperm.RoleUser, status: tenant.StatusActive, owner: 1, assigned: true}
			res, _ := f.request(t, r.Method, path, "", cookie)
			if res.SubCode != 40301 {
				t.Errorf("%s without permission: %+v", key, res)
			}
		}
	}
	if len(required) != 0 {
		t.Fatalf("missing registered authorizer routes: %v", required)
	}
}

type tenantProfiles struct {
	tenantID  int64
	accountID *int64
}

func (s *tenantProfiles) ListProfilesForTenant(_ context.Context, tid int64, uid *int64) ([]authorizer.TenantSummary, error) {
	s.tenantID, s.accountID = tid, uid
	return []authorizer.TenantSummary{
		{Summary: authorizer.Summary{AppID: "wx", NickName: "demo"}, ServiceType: 0},
		{Summary: authorizer.Summary{AppID: "wx2", NickName: "demo2"}, ServiceType: 2},
	}, nil
}

type authorizerBusiness struct {
	adminapi.Registry
	app string
}

func (s *authorizerBusiness) ForceRefreshAuthorizerToken(_ context.Context, app string) (time.Time, error) {
	s.app = app
	return time.Unix(25, 0).UTC(), nil
}

type tokenRecorder struct {
	tokenaudit.Nop
	calls int
}

func (r *tokenRecorder) Record(tokenaudit.Record) { r.calls++ }

func TestAuthorizedListAndTokenRefresh(t *testing.T) {
	f := newFixture(t)
	f.router = gin.New()
	scopes := &scopeData{role: tenantperm.RoleUser, status: tenant.StatusActive, owner: 1, assigned: true, granted: true}
	profiles := &tenantProfiles{}
	biz := &authorizerBusiness{}
	recorder := &tokenRecorder{}
	admin := adminapi.New(adminapi.Deps{Registry: biz, TokenAudit: recorder, Logger: slog.Default()})
	a := New(Deps{Accounts: f.accounts, SMS: f.codes, Sessions: usersession.NewStore(f.cache), Management: scopes,
		Ownership: scopes, Profiles: profiles, Authorizers: admin.TenantAuthorizers(), Oplog: f.logs})
	a.Register(f.router.Group("/api/v1"))
	cookie := f.loginSMS(t)
	for _, role := range []tenantperm.Role{tenantperm.RoleOwner, tenantperm.RoleAdmin, tenantperm.RoleUser} {
		scopes.role = role
		res, _ := f.request(t, "GET", "/tenants/1/authorizers", "", cookie)
		if profiles.tenantID != 1 || (profiles.accountID != nil) != (role == tenantperm.RoleUser) || (profiles.accountID != nil && *profiles.accountID != f.accounts.row.ID) {
			t.Fatalf("role %v got filter %+v", role, profiles)
		}
		var d struct{ Items []map[string]any }
		if err := json.Unmarshal(res.Data, &d); err != nil || res.Code != 200 || len(d.Items) != 2 {
			t.Fatalf("list %+v %v", res, err)
		}
		for i, want := range []struct {
			appid       string
			serviceType float64
		}{{"wx", 0}, {"wx2", 2}} {
			item := d.Items[i]
			if len(item) != 6 || item["appid"] != want.appid || item["service_type"] != want.serviceType {
				t.Errorf("list item %d: got %v, want appid %q and service_type %v", i, item, want.appid, want.serviceType)
			}
		}
	}
	res, _ := f.request(t, "POST", "/tenants/1/authorizers/wx/token/refresh", "", cookie)
	if res.Code != 200 || !strings.Contains(string(res.Data), "expires_at") || biz.app != "wx" || recorder.calls != 0 || len(f.logs.rows) != 1 {
		t.Fatalf("refresh %+v app=%s token audits=%d logs=%v", res, biz.app, recorder.calls, f.logs.rows)
	}
	rec := f.logs.rows[0]
	if rec.Actor.ID != f.accounts.row.ID || rec.Actor.Type != oplog.ActorTenant || rec.Target.AppID != "wx" || rec.Action != "token.refresh" {
		t.Fatalf("audit %+v", rec)
	}
}

// Register uses the real handlers. Count entries at their service boundary; the MP
// registry returns an identifiable business error without constructing a WeChat client.
type matrixAuthorizers struct {
	adminapi.Registry
	adminapi.AuthorizerStore
	ClaimStore
	adminapi.EndpointService
	onPolicies func()
	mp         *matrixMP
	calls      int
}

func (m *matrixAuthorizers) MPFiling(context.Context) (adminapi.MPFilingService, error) {
	m.calls++
	return nil, mpdev.ErrNotMiniProgram
}

func (m *matrixAuthorizers) MPDev(context.Context) (adminapi.MPDevService, error) {
	if m.mp != nil {
		return m.mp, nil
	}
	m.calls++
	return nil, mpdev.ErrNotMiniProgram
}
func (m *matrixAuthorizers) AuthorizerRepo() adminapi.AuthorizerStore { return m }
func (m *matrixAuthorizers) GetProfile(context.Context, string) (*authorizer.Profile, error) {
	m.calls++
	return &authorizer.Profile{AppID: "wx"}, nil
}
func (m *matrixAuthorizers) ForceRefreshAuthorizerToken(context.Context, string) (time.Time, error) {
	m.calls++
	return time.Time{}, nil
}
func (m *matrixAuthorizers) Endpoints() adminapi.EndpointService { return m }
func (f *matrixAuthorizers) GetForTenant(ctx context.Context, _ int64, app string) (*dispatch.Endpoint, error) {
	return f.Get(ctx, app)
}
func (m *matrixAuthorizers) Get(context.Context, string) (*dispatch.Endpoint, error) {
	m.calls++
	return &dispatch.Endpoint{}, nil
}
func (m *matrixAuthorizers) SaveForTenant(_ context.Context, tid int64, _ string, _ string, _ bool) (*dispatch.SaveResult, error) {
	if tid != 1 {
		panic("wrong tenant")
	}
	m.calls++
	return &dispatch.SaveResult{Endpoint: &dispatch.Endpoint{}}, nil
}
func (m *matrixAuthorizers) RotateForTenant(_ context.Context, tid int64, _ string) (string, error) {
	if tid != 1 {
		panic("wrong tenant")
	}
	m.calls++
	return "test-only", nil
}
func (m *matrixAuthorizers) DeleteForTenant(_ context.Context, tid int64, _ string) error {
	if tid != 1 {
		panic("wrong tenant")
	}
	m.calls++
	return nil
}

func (m *matrixAuthorizers) UnbindOwnership(_ context.Context, _ string, tid int64) (authorizer.OwnershipChange, error) {
	m.calls++
	return authorizer.OwnershipChange{Previous: &tid}, nil
}

func TestBusinessDispatchMatrix(t *testing.T) {
	f := newFixture(t)
	services := &matrixAuthorizers{}
	users := &mpLoginProbe{dispatched: &services.calls}
	users.scope.TenantID, users.scope.AppID = 1, "wx"
	stats := &analyticsProbe{dispatched: &services.calls}
	scopes := &stats.scopeData
	flow := &claimBusiness{syncProfile: func(app string) error {
		if app != "wx" {
			t.Fatalf("unexpected profile appid: %s", app)
		}
		services.calls++
		return nil
	}}
	admin := adminapi.New(adminapi.Deps{Registry: services, Logger: slog.Default()})
	a := New(Deps{Accounts: f.accounts, SMS: f.codes, Sessions: usersession.NewStore(f.cache),
		OpenGroups: users, MPLogin: users, Analytics: &analytics.Service{Store: stats}, Management: stats, Ownership: scopes, Claims: services, AuthFlow: flow, TemplatePolicies: services, Authorizers: admin.TenantAuthorizers()})
	f.router = gin.New()
	a.Register(f.router.Group("/api/v1", func(c *gin.Context) { c.Request.Header.Set("X-Workspace-Request", "1") }))
	sid := f.loginSMS(t)
	for _, route := range a.routes {
		if !strings.Contains(route.Path, ":appid") {
			continue
		}
		path := strings.NewReplacer(":tid", "1", ":appid", "wx", ":id", "7").Replace(route.Path)
		for _, role := range []tenantperm.Role{tenantperm.RoleOwner, tenantperm.RoleAdmin, tenantperm.RoleUser} {
			for _, owned := range []int64{1, 2} {
				for _, assigned := range []bool{false, true} {
					for _, granted := range []bool{false, true} {
						*scopes = scopeData{role: role, status: tenant.StatusActive, owner: owned, assigned: assigned, granted: granted}
						services.mp = nil
						if strings.HasSuffix(route.Path, "/commit") {
							services.mp = &matrixMP{calls: &services.calls}
						}
						services.calls = 0
						res, _ := f.request(t, route.Method, path, `{"url":"https://notify.example","action":"set","template_id":"42","user_version":"v1"}`, sid)
						want := 0
						switch {
						case owned != 1 || (role == tenantperm.RoleUser && !assigned):
							want = httpx.SubNotFound
						case role != tenantperm.RoleOwner && route.Perm != PermMember && !granted:
							want = httpx.SubForbidden
						}
						if want == 0 && (strings.HasSuffix(route.Path, "/template-drafts") || strings.HasSuffix(route.Path, "/import-and-commit")) {
							want = httpx.SubForbidden // 未开启开发者模式，即使有提交权限也应在访问平台草稿箱前拒绝。
						}
						if want == 0 && strings.HasSuffix(route.Path, "/oa-entry") && services.calls == 0 && res.Code == 200 && string(res.Data) == `{"enabled":false}` {
							continue
						}
						if want == 0 && services.calls == 1 && (res.Code == 200 || res.SubCode == httpx.SubNotMiniProgram) {
							continue
						}
						if want != 0 && services.calls == 0 && res.SubCode == want {
							continue
						}
						t.Fatalf("%s %s role=%v owner=%d assigned=%t granted=%t result=%+v calls=%d wantSub=%d", route.Method, path, role, owned, assigned, granted, res, services.calls, want)
					}
				}
			}
		}
	}
}

type matrixMP struct {
	adminapi.MPDevService
	calls *int
}

func (m *matrixMP) Commit(_ context.Context, app string, in mpdev.CommitInput) (*mpversion.Version, error) {
	if app != "wx" || in.TemplateID != 42 {
		panic("unexpected upload")
	}
	(*m.calls)++
	return &mpversion.Version{}, nil
}
func (m *matrixMP) Templates(context.Context, int) ([]wxopen.Template, error) {
	return []wxopen.Template{{TemplateID: 42}, {TemplateID: 43}, {TemplateID: 44}}, nil
}

func (m *matrixAuthorizers) Policies(context.Context, []int64) (map[int64]mpdev.TemplatePolicy, error) {
	if m.onPolicies != nil {
		m.onPolicies()
	}
	return map[int64]mpdev.TemplatePolicy{42: {Visibility: 2, TenantIDs: []int64{1}}, 44: {Visibility: 1}}, nil
}

func TestTenantTemplateListAndHiddenTemplate(t *testing.T) {
	f := newFixture(t)
	scopes := &scopeData{role: tenantperm.RoleOwner, status: tenant.StatusActive, owner: 1}
	services := &matrixAuthorizers{}
	services.mp = &matrixMP{calls: &services.calls}
	admin := adminapi.New(adminapi.Deps{Registry: services, Logger: slog.Default()})
	a := New(Deps{Accounts: f.accounts, SMS: f.codes, Sessions: usersession.NewStore(f.cache), Management: scopes, Ownership: scopes, TemplatePolicies: services, Authorizers: admin.TenantAuthorizers()})
	f.router = gin.New()
	a.Register(f.router.Group("/api/v1"))
	cookie := f.loginSMS(t)
	list, _ := f.request(t, "GET", "/tenants/1/templates", "", cookie)
	var d struct {
		Items []struct {
			ID string `json:"template_id"`
		}
	}
	if err := json.Unmarshal(list.Data, &d); err != nil || len(d.Items) != 2 || d.Items[0].ID != "42" || d.Items[1].ID != "44" {
		t.Fatalf("template list %s %v", list.Data, err)
	}
	scopes.role, scopes.granted, scopes.assigned = tenantperm.RoleUser, true, true
	res, _ := f.request(t, "POST", "/tenants/1/authorizers/wx/commit", `{"template_id":"43","user_version":"v1"}`, cookie)
	if res.SubCode != 40401 || services.calls != 0 {
		t.Fatalf("hidden template %+v uploads=%d", res, services.calls)
	}
}

func TestCommitAfterOwnershipMovesDuringValidation(t *testing.T) {
	f := newFixture(t)
	scopes := &scopeData{role: tenantperm.RoleOwner, status: tenant.StatusActive, owner: 1}
	biz := &matrixAuthorizers{onPolicies: func() { scopes.owner = 2 }}
	biz.mp = &matrixMP{calls: &biz.calls}
	admin := adminapi.New(adminapi.Deps{Registry: biz, Logger: slog.Default()})
	f.router = gin.New()
	New(Deps{Accounts: f.accounts, SMS: f.codes, Sessions: usersession.NewStore(f.cache), Management: scopes, Ownership: scopes, TemplatePolicies: biz, Authorizers: admin.TenantAuthorizers()}).Register(f.router.Group("/api/v1"))
	got, _ := f.request(t, "POST", "/tenants/1/authorizers/wx/commit", `{"template_id":"42","user_version":"v1"}`, f.loginSMS(t))
	if got.SubCode != 40401 || biz.calls != 0 {
		t.Fatalf("response=%+v uploads=%d after tenant changed", got, biz.calls)
	}
}

type auditOnly struct{ *scopeData }

func (a auditOnly) HasPermission(_ context.Context, _ int64, _ tenantperm.Role, k tenantperm.Key) (bool, error) {
	return k == tenantperm.MPAudit, nil
}
func (m *matrixMP) SubmitAudit(_ context.Context, _ string, _ mpdev.AuditInput) (*mpversion.Version, error) {
	(*m.calls)++
	return &mpversion.Version{}, nil
}
func TestAutoReleaseNeedsReleasePermission(t *testing.T) {
	f := newFixture(t)
	scopes := auditOnly{&scopeData{role: tenantperm.RoleUser, status: tenant.StatusActive, owner: 1, assigned: true}}
	biz := &matrixAuthorizers{}
	biz.mp = &matrixMP{calls: &biz.calls}
	admin := adminapi.New(adminapi.Deps{Registry: biz, Logger: slog.Default()})
	a := New(Deps{Accounts: f.accounts, SMS: f.codes, Sessions: usersession.NewStore(f.cache), Management: scopes, Ownership: scopes, Authorizers: admin.TenantAuthorizers()})
	f.router = gin.New()
	a.Register(f.router.Group("/api/v1"))
	cookie := f.loginSMS(t)
	path := "/tenants/1/authorizers/wx/audit"
	res, _ := f.request(t, "POST", path, `{"version_id":"42","auto_release":true}`, cookie)
	if res.Code != 403 || biz.calls != 0 {
		t.Fatalf("unexpected auto release %+v calls=%d", res, biz.calls)
	}
	res, _ = f.request(t, "POST", path, `{"auto_release":false}`, cookie)
	if res.Code != 200 || biz.calls != 1 {
		t.Fatalf("ordinary audit %+v calls=%d", res, biz.calls)
	}
}
