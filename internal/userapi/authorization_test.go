package userapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authflow"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpregistration"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
	"github.com/gin-gonic/gin"
)

type claimBusiness struct {
	pre, exchanges, claims int
	registrationScope      authorizer.RegistrationScope
	claimErr               error
	afterExchange          func()
	syncProfile            func(string) error
}

func (s *claimBusiness) SyncAuthorizedProfile(_ context.Context, app string) error {
	return s.syncProfile(app)
}

func (s *claimBusiness) PreAuthCode(context.Context) (string, error) { s.pre++; return "fakepre", nil }
func (s *claimBusiness) ComponentAppID() string                      { return "comp" }
func (s *claimBusiness) Exchange(context.Context, string) (string, error) {
	s.exchanges++
	if s.afterExchange != nil {
		s.afterExchange()
	}
	return "appid", nil
}
func (s *claimBusiness) ClaimOwnership(ctx context.Context, _ string, tid *int64) (authorizer.OwnershipChange, error) {
	s.claims++
	if s.afterExchange != nil {
		if err := ctx.Err(); err != nil {
			return authorizer.OwnershipChange{}, err
		}
		if _, ok := ctx.Deadline(); !ok {
			return authorizer.OwnershipChange{}, errors.New("ownership write has no deadline")
		}
	}
	return authorizer.OwnershipChange{Current: tid}, s.claimErr
}
func (s *claimBusiness) UnbindOwnership(_ context.Context, _ string, tid int64) (authorizer.OwnershipChange, error) {
	return authorizer.OwnershipChange{Previous: &tid}, nil
}

func TestTenantSyncProfile(t *testing.T) {
	f := newFixture(t)
	f.router = gin.New()
	scopes := &scopeData{role: tenantperm.RoleOwner, status: tenant.StatusActive, owner: 1}
	var syncErr error
	biz := &claimBusiness{syncProfile: func(string) error { return syncErr }}
	New(Deps{Accounts: f.accounts, SMS: f.codes, Sessions: usersession.NewStore(f.cache), Management: scopes,
		Ownership: scopes, AuthFlow: biz, Oplog: f.logs}).Register(f.router.Group("/api/v1"))
	sid := f.loginSMS(t)
	const path = "/tenants/1/authorizers/wx/profile/refresh"
	res, _ := f.request(t, "POST", path, "", sid)
	if res.Code != 200 || len(f.logs.rows) != 1 || f.logs.rows[0].Action != "authorizer.profile.refresh" || f.logs.rows[0].Target.AppID != "wx" {
		t.Fatalf("response=%+v logs=%v", res, f.logs.rows)
	}
	syncErr = authorizer.ErrNeedReauth
	res, _ = f.request(t, "POST", path, "", sid)
	if res.SubCode != httpx.SubNeedReauth {
		t.Fatalf("revoked account: %+v", res)
	}
}

func TestTenantAuthorizeClaim(t *testing.T) {
	f := newFixture(t)
	f.router = gin.New()
	scopes := &scopeData{role: tenantperm.RoleOwner, status: tenant.StatusActive, owner: 1}
	biz := &claimBusiness{}
	a := New(Deps{Accounts: f.accounts, SMS: f.codes, Cache: f.cache, Sessions: usersession.NewStore(f.cache), Management: scopes, Ownership: scopes,
		Claims: biz, AuthFlow: biz, RedirectHosts: func(context.Context) ([]string, error) { return []string{"portal.example"}, nil }, Oplog: f.logs})
	f.router.Use(func(c *gin.Context) {
		if strings.HasSuffix(c.Request.URL.Path, "/authorizers/claim") {
			ctx, cancel := context.WithCancel(c.Request.Context())
			defer cancel()
			c.Request = c.Request.WithContext(ctx)
			biz.afterExchange = cancel
		}
		c.Next()
	})
	a.Register(f.router.Group("/api/v1"))
	sid := f.loginSMS(t)
	const path = "/tenants/1/auth-url?redirect_uri="
	good := url.QueryEscape("https://portal.example/r?keep=1")
	for _, q := range []string{url.QueryEscape("https://portal.example.evil"), good + "&kind=unknown", good + "&auth_type=0", good + "&kind=%zz"} {
		res, _ := f.request(t, "GET", path+q, "", sid)
		if res.Code != 400 || biz.pre != 0 {
			t.Fatalf("invalid request: %+v upstream %d", res, biz.pre)
		}
	}
	for _, conflict := range []bool{false, true} {
		res, _ := f.request(t, "GET", path+good+"&kind=mobile&auth_type=2", "", sid)
		var link struct {
			URL, Kind string
			AuthType  int `json:"auth_type"`
		}
		if err := json.Unmarshal(res.Data, &link); err != nil || link.Kind != "mobile" || link.AuthType != 2 {
			t.Fatal(res, err)
		}
		u, err := url.Parse(link.URL)
		if err != nil {
			t.Fatal(err)
		}
		redirect, err := url.Parse(u.Query().Get("redirect_uri"))
		if err != nil {
			t.Fatal(err)
		}
		state := redirect.Query().Get("state")
		if state == "" || redirect.Query().Get("keep") != "1" {
			t.Fatal("bad redirect")
		}
		body := fmt.Sprintf(`{"state":%q,"auth_code":"fakecode-%t"}`, state, conflict)
		if conflict {
			biz.claimErr = authorizer.ErrOwnedByOther
		}
		res, _ = f.request(t, "POST", "/tenants/1/authorizers/claim", body, sid)
		if conflict && res.SubCode != 40907 || !conflict && res.Code != 200 {
			t.Fatal(res)
		}
		last := f.logs.rows[len(f.logs.rows)-1]
		if last.Target.AppID != "appid" || *last.Target.TenantID != 1 || last.Detail != nil {
			t.Fatal(last)
		}
		res, _ = f.request(t, "POST", "/tenants/1/authorizers/claim", body, sid)
		if res.SubCode != 40003 {
			t.Fatal(res)
		}
	}
	if biz.pre != 2 || biz.exchanges != 2 || biz.claims != 2 || biz.registrationScope.RequireAuthorization {
		t.Fatal(biz)
	}
}

func (s *claimBusiness) ExchangeExpected(ctx context.Context, code, expected string) (string, error) {
	if expected != "wxregistered" || strings.HasPrefix(code, "wrong") {
		return "", authflow.ErrUnexpectedAppID
	}
	s.exchanges++
	return expected, nil
}

func (s *claimBusiness) ClaimRegisteredMiniProgram(_ context.Context, app string, scope authorizer.RegistrationScope) (authorizer.OwnershipChange, error) {
	if app != "wxregistered" {
		return authorizer.OwnershipChange{}, authflow.ErrUnexpectedAppID
	}
	s.registrationScope = scope
	s.claims++
	return authorizer.OwnershipChange{Current: &scope.TenantID}, s.claimErr
}

type registrationClaimProbe struct {
	RegistrationService
}

func (p registrationClaimProbe) Get(_ context.Context, actor mpregistration.Actor, id int64) (mpregistration.Attempt, error) {
	if actor.Platform || actor.TenantID != 1 || id != 8 {
		return mpregistration.Attempt{}, mpregistration.ErrNotFound
	}
	return mpregistration.Attempt{ID: id, AppID: "wxregistered", Status: mpregistration.Partial, Recovery: "authorize_existing"}, nil
}

func TestRegistrationClaimChecksExpectedAccount(t *testing.T) {
	f := newFixture(t)
	f.router = gin.New()
	scopes := &registrationPermissions{scopeData: &scopeData{role: tenantperm.RoleAdmin, status: tenant.StatusActive}, allowed: tenantperm.AuthorizerAuthorize}
	biz := &claimBusiness{}
	New(Deps{Accounts: f.accounts, SMS: f.codes, Cache: f.cache, Sessions: usersession.NewStore(f.cache), Management: scopes, Registration: registrationClaimProbe{}, Claims: biz, AuthFlow: biz, RedirectHosts: func(context.Context) ([]string, error) { return []string{"portal.example"}, nil }}).Register(f.router.Group("/api/v1"))
	f.loginSMS(t)
	f.accounts.row.SessionVersion = 6
	sid := f.loginSMS(t)
	const path = "/tenants/1/auth-url?redirect_uri=https://portal.example/r&auth_type=2&registration_id=8"
	const scan = "/tenants/1/authorizers/scan-attempts"
	if res, _ := f.request(t, "GET", path, "", sid); res.Code != 403 || biz.pre != 0 {
		t.Fatal(res, biz)
	}
	for _, kind := range []string{"pc", "scan"} {
		for _, code := range []string{"wrong", "correct", "revoked", "during", "version"} {
			scopes.role = tenantperm.RoleOwner
			before := biz.claims
			biz.registrationScope = authorizer.RegistrationScope{}
			biz.claimErr = nil
			var link struct{ URL string }
			var res response
			if kind == "pc" {
				res, _ = f.request(t, "GET", path, "", sid)
			} else {
				res, _ = f.request(t, "POST", scan, `{"auth_type":2,"registration_id":"8"}`, sid)
			}
			if err := json.Unmarshal(res.Data, &link); err != nil || link.URL == "" {
				t.Fatal(res, err)
			}
			u, _ := url.Parse(link.URL)
			r, _ := url.Parse(u.Query().Get("redirect_uri"))
			if code == "version" {
				f.accounts.row.SessionVersion++
				sid = f.loginSMS(t)
			}
			if code == "during" {
				biz.claimErr = authorizer.ErrRegistrationScope
			}
			if code == "revoked" {
				scopes.role = tenantperm.RoleAdmin
			}
			if kind == "pc" {
				res, _ = f.request(t, "POST", "/tenants/1/authorizers/claim", fmt.Sprintf(`{"state":%q,"auth_code":%q}`, r.Query().Get("state"), code), sid)
				if res.Code != map[string]int{"correct": 200, "wrong": 409, "revoked": 403, "during": 403, "version": 400}[code] {
					t.Fatal(res)
				}
			} else {
				w := httptest.NewRecorder()
				f.router.ServeHTTP(w, httptest.NewRequest("GET", r.RequestURI()+"&auth_code="+code+"-scan", nil))
				if strings.HasSuffix(w.Header().Get("Location"), "=succeeded") != (code == "correct") {
					t.Fatal(w.Header())
				}
			}
			if code == "correct" || code == "during" {
				want := authorizer.RegistrationScope{RequireAuthorization: true, SessionVersion: f.accounts.row.SessionVersion, TenantID: 1, AccountID: f.accounts.row.ID}
				if biz.registrationScope != want {
					t.Fatal(kind, code, biz.registrationScope)
				}
			}
			if (biz.claims > before) != (code == "correct" || code == "during") {
				t.Fatal(kind, code, biz)
			}
		}
	}
}
