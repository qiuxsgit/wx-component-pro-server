package userapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/officialcontent"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
)

type officialProfileProbe struct {
	profile authorizer.Profile
	calls   int
}

func (p *officialProfileProbe) GetProfile(context.Context, string) (*authorizer.Profile, error) {
	p.calls++
	return &p.profile, nil
}

func TestOfficialContentAccountScopeAndPermissions(t *testing.T) {
	f := newFixture(t)
	f.router = gin.New()
	scopes := &scopeData{role: tenantperm.RoleUser, status: tenant.StatusActive, owner: 1}
	profile := &officialProfileProbe{profile: authorizer.Profile{AccountType: 1, AuthStatus: authorizer.AuthStatusAuthorized, FuncIDs: []int{11}}}
	svc := officialcontent.New(officialcontent.Deps{Profiles: profile})
	a := New(Deps{Accounts: f.accounts, SMS: f.codes, Cache: f.cache, Sessions: usersession.NewStore(f.cache),
		Management: scopes, Ownership: scopes, Oplog: f.logs})
	legacy := legacyAPI{API: a, OfficialContent: svc}
	legacy.register(f.router.Group("/api/v1"))
	sid := f.loginSMS(t)
	const base = "/tenants/1/authorizers/wxtest/content"
	cases := []struct {
		method, endpoint string
		cookie           *http.Cookie
		subCode          int
	}{
		{"GET", "/capabilities", nil, 40101},
		{"GET", "/capabilities", sid, 40401},
	}
	for _, tc := range cases {
		result, _ := f.request(t, tc.method, base+tc.endpoint, "", tc.cookie)
		if result.SubCode != tc.subCode || profile.calls != 0 {
			t.Fatalf("result=%+v, profile reads=%d", result, profile.calls)
		}
	}
	scopes.assigned = true
	result, _ := f.request(t, "GET", base+"/capabilities", "", sid)
	if result.Code != 200 || !strings.Contains(string(result.Data), `"publish":{"available":false,"reason":"permission"}`) {
		t.Fatalf("capabilities=%+v", result)
	}
	for _, endpoint := range []string{"/drafts", "/publish-jobs", "/platform-drafts"} {
		result, _ = f.request(t, "POST", base+endpoint, "{}", sid)
		if result.SubCode != 40301 {
			t.Fatalf("mutation %s without permission: %+v", endpoint, result)
		}
	}
	scopes.granted = true
	result, _ = f.request(t, "POST", base+"/drafts", "{}", sid)
	if result.Code != 400 {
		t.Fatalf("missing workspace request header: %+v", result)
	}
	req := httptest.NewRequest("POST", "/api/v1"+base+"/drafts", strings.NewReader("{}"))
	req.AddCookie(sid)
	req.Header.Set("X-Workspace-Request", "1")
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)
	if !strings.Contains(w.Body.String(), "每组草稿可保存") {
		t.Fatalf("assigned user with permission did not reach validation: %s", w.Body)
	}
	profile.profile.AccountType = 2
	result, _ = f.request(t, "GET", base+"/capabilities", "", sid)
	if result.Code != 403 {
		t.Fatalf("mini program entered content management: %+v", result)
	}
	scopes.owner = 2
	result, _ = f.request(t, "GET", base+"/capabilities", "", sid)
	if result.SubCode != 40401 {
		t.Fatalf("other tenant obtained account details: %+v", result)
	}
}
