package router_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/router"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/userapi"
)

type siteConfig platformsetting.PublicSite

func (s siteConfig) PublicSite(context.Context) (platformsetting.PublicSite, error) {
	return platformsetting.PublicSite(s), nil
}

func TestPublicSiteSettings(t *testing.T) {
	const consoleURL = "https://console.example.com"
	d := testDeps()
	d.PublicSite = siteConfig{ConsoleURL: consoleURL, PlatformName: "开源平台"}
	r := router.New(d)
	const path = "/api/public/v1/site"
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	var envelope struct {
		Code int
		Data map[string]any
	}
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	icon, hasIcon := envelope.Data["icon_url"]
	if envelope.Code != 200 || len(envelope.Data) != 6 || envelope.Data["wechat_name"] != "" || envelope.Data["wechat_guide"] != "" || envelope.Data["wechat_qrcode_url"] != nil || envelope.Data["console_url"] != consoleURL || envelope.Data["platform_name"] != "开源平台" || !hasIcon || icon != nil || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("public configuration = %s, headers=%v", w.Body, w.Header())
	}
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPut, path, nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("public write status = %d", w.Code)
	}
}

func TestPublicSiteUsesFirstConfiguredOrigin(t *testing.T) {
	d := testDeps()
	d.PublicSite = siteConfig{}
	d.User = userapi.New(userapi.Deps{PublicOrigins: []string{"first", "second"}})
	w := httptest.NewRecorder()
	router.New(d).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/public/v1/site", nil))
	var response struct {
		Data map[string]any
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Data["public_url"] != "first" {
		t.Fatalf("unexpected public site: %s", w.Body)
	}
}

func TestTenantAPIRegistration(t *testing.T) {
	d := testDeps()
	d.User = userapi.New(userapi.Deps{})
	routes := router.New(d).Routes()
	for _, want := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/auth/captcha"},
		{http.MethodPost, "/api/v1/auth/sms-code"},
		{http.MethodPost, "/api/v1/auth/login/sms"},
		{http.MethodPost, "/api/v1/auth/login/password"},
		{http.MethodPost, "/api/v1/auth/password"},
		{http.MethodPost, "/api/v1/auth/logout"},
		{http.MethodGet, "/api/v1/auth/me"},
		{http.MethodGet, "/api/v1/tenants"},
		{http.MethodPost, "/api/v1/tenants"},
	} {
		found := false
		for _, route := range routes {
			if route.Method == want.method && route.Path == want.path {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("missing %s %s", want.method, want.path)
		}
	}
}

func TestCallbackRoutesArePlatformOnly(t *testing.T) {
	d := testDeps()
	d.Registry = &fakeRegistry{}
	d.Admin = adminapi.New(adminapi.Deps{Logger: d.Logger})
	d.User = userapi.New(userapi.Deps{})
	routes := make(map[string]bool)
	for _, route := range router.New(d).Routes() {
		routes[route.Method+" "+route.Path] = true
	}

	for _, route := range []string{
		"GET /api/v1/tenants/:tid/callback-events",
		"GET /api/v1/tenants/:tid/callback-events/:id",
		"POST /api/v1/tenants/:tid/authorizers/:appid/callback-events/:id/replay",
	} {
		if routes[route] {
			t.Errorf("retired route still registered: %s", route)
		}
	}
	for _, route := range []string{
		"GET /api/admin/v1/platform/callback-events",
		"GET /api/admin/v1/platform/callback-events/:id",
		"POST /api/admin/v1/platform/callback-events/:id/replay",
		"POST /wx/isv/callback",
		"POST /wx/isv/app/:appid/callback",
		"GET /api/v1/tenants/:tid/authorizers/:appid/endpoint",
	} {
		if !routes[route] {
			t.Errorf("missing route: %s", route)
		}
	}
}
