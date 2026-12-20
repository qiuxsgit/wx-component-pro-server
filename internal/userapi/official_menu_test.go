package userapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/officialcontent"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/officialmenu"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
)

type menuAccess struct {
	*scopeData
	key    tenantperm.Key
	revoke bool
}

func (m *menuAccess) HasPermission(_ context.Context, _ int64, _ tenantperm.Role, k tenantperm.Key) (bool, error) {
	ok := k == m.key
	if m.revoke {
		m.key = ""
	}
	return ok, nil
}

func TestOfficialMenuScope(t *testing.T) {
	f := newFixture(t)
	f.router = gin.New()
	m := &menuAccess{scopeData: &scopeData{role: tenantperm.RoleUser, status: tenant.StatusActive, owner: 1}}
	p := &officialProfileProbe{}
	p.profile.AppID = "wxtest"
	svc := officialcontent.New(officialcontent.Deps{Profiles: p, Cache: f.cache})
	a := New(Deps{Accounts: f.accounts, SMS: f.codes, Cache: f.cache, Sessions: usersession.NewStore(f.cache), Management: m, Ownership: m, Oplog: f.logs})
	legacy := legacyAPI{API: a, OfficialContent: svc, OfficialMenu: officialmenu.New(nil, nil, svc)}
	legacy.register(f.router.Group("/api/v1"))
	sid := f.loginSMS(t)
	const base = "/tenants/1/authorizers/wxtest/menu/"
	check := func(path string, want int) {
		t.Helper()
		res, _ := f.request(t, "GET", base+path, "", sid)
		if res.SubCode != want {
			t.Fatalf("%s %+v", path, res)
		}
	}
	check("drafts", 40401)
	m.assigned = true
	m.owner = 2
	check("live", 40401)
	if p.calls != 0 {
		t.Fatal("read profile outside account scope")
	}
	m.owner = 1
	p.profile.AccountType = 2
	res, _ := f.request(t, "GET", base+"drafts", "", sid)
	if res.Code != 403 {
		t.Fatalf("mini program: %+v", res)
	}
	p.profile.AccountType = 1
	if alias, _ := f.request(t, "GET", "/tenants/1/authorizers/WxTest/menu/live", "", sid); alias.SubCode != 40401 {
		t.Fatalf("case alias: %+v", alias)
	}
	check("tags", 40301)
	m.key = "oa.menu.manage"
	res, _ = f.request(t, "POST", base+"save", "{}", sid)
	if res.Code != 400 {
		t.Fatalf("missing header: %+v", res)
	}
	post := func(path, body string) response {
		t.Helper()
		req := httptest.NewRequest("POST", "/api/v1"+base+path, strings.NewReader(body))
		req.AddCookie(sid)
		req.Header.Set("X-Workspace-Request", "1")
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, req)
		var got response
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(w.Body.String())
		}
		return got
	}
	for _, key := range []tenantperm.Key{"oa.menu.manage", "oa.menu.publish", ""} {
		m.key = key
		for _, path := range []string{"save", "discard", "import", "publish", "remove", "resolve", "match"} {
			want := 403
			if (key == "oa.menu.manage" && (path == "save" || path == "discard" || path == "import")) || (key == "oa.menu.publish" && (path == "publish" || path == "remove" || path == "resolve")) || (key != "" && path == "match") {
				want = 400
			}
			if got := post(path, "{"); got.Code != want {
				t.Errorf("%s %s %+v", key, path, got)
			}
		}
		if key != "" {
			before := p.calls
			got, _ := f.request(t, "GET", base+"tags", "", sid)
			if p.calls == before || got.Code != 403 {
				t.Errorf("expected expired authorization for tags %s %+v", key, got)
			}
		}
	}
	m.key = "oa.menu.manage"
	m.revoke = true
	if got := post("save", "{}"); got.SubCode != 40301 {
		t.Fatalf("permission revoked before lock: %+v", got)
	}
	m.role = tenantperm.RoleOwner
	got := post("match", `{"user_id":"secret-openid"}`)
	rec := f.logs.rows[len(f.logs.rows)-1]
	if got.Code != 403 || rec.Action != "oa.menu.match" || rec.Target.AppID != "wxtest" || rec.Actor.ID != f.accounts.row.ID || rec.Detail != nil {
		t.Fatalf("match %+v audit %+v", got, rec)
	}
}

func TestMenuErrorRedactsUserInput(t *testing.T) {
	for _, err := range []error{&wxopen.APIError{ErrCode: 40003, ErrMsg: "secret-openid"}, fmt.Errorf("secret-openid: %w", officialcontent.ErrReauthorize)} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("POST", "/menu/match", nil)
		menuError(c, err)
		if strings.Contains(w.Body.String(), "secret-openid") {
			t.Fatal("sensitive data in menu response")
		}
	}
}

func TestMenuErrorReason(t *testing.T) {
	for code, reason := range map[int]string{40003: "OpenID", 40007: "素材", 40054: "子菜单链接域名", 40055: "菜单链接域名", 65316: "3 个域名", 65320: "匹配条件", 99999: "微信菜单操作失败"} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("POST", "/menu/match", nil)
		menuError(c, &wxopen.APIError{ErrCode: code, ErrMsg: "secret-openid"})
		body := w.Body.String()
		if !strings.Contains(body, reason) || !strings.Contains(body, fmt.Sprintf("（%d）", code)) || strings.Contains(body, "secret-openid") {
			t.Errorf("unexpected response for %d, want %s and sanitized code", code, reason)
		}
	}
}
