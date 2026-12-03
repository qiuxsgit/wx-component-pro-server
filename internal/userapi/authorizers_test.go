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
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tokenaudit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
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
		"GET ": PermMember, "GET /funcinfo": PermMember, "GET /slots": PermMember,
		"GET /versions": PermMember, "GET /audits": PermMember, "GET /history-versions": PermMember,
		"GET /qrcode": PermMember, "GET /domain": PermMember, "GET /privacy": PermMember,
		"GET /endpoint": tenantperm.DispatchManage, "POST /audit": tenantperm.MPAudit,
		"DELETE /audit": tenantperm.MPAudit, "POST /sync": tenantperm.MPAudit,
		"POST /release": tenantperm.MPRelease, "POST /revert": tenantperm.MPRelease,
		"POST /domain": tenantperm.MPDomain, "POST /privacy": tenantperm.MPPrivacy,
		"PUT /endpoint": tenantperm.DispatchManage, "DELETE /endpoint": tenantperm.DispatchManage,
		"POST /endpoint/secret": tenantperm.DispatchManage, "POST /token/refresh": tenantperm.TokenRefresh,
	}
	for _, r := range a.routes {
		if !strings.Contains(r.Path, ":appid") {
			continue
		}
		key := r.Method + " " + strings.TrimPrefix(r.Path, prefix)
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

func (s *tenantProfiles) ListProfilesForTenant(_ context.Context, tid int64, uid *int64) ([]authorizer.Summary, error) {
	s.tenantID, s.accountID = tid, uid
	return []authorizer.Summary{{AppID: "wx", NickName: "demo"}}, nil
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
		if err := json.Unmarshal(res.Data, &d); err != nil || len(d.Items) != 1 || len(d.Items[0]) != 5 || d.Items[0]["appid"] != "wx" {
			t.Fatalf("list %+v %v", res, err)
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
