package router_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/router"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/userapi"
)

type siteURL string

func (u siteURL) ConsoleURL(context.Context) (string, error) { return string(u), nil }

func TestPublicSiteSettings(t *testing.T) {
	const consoleURL = "https://console.example.com"
	d := testDeps()
	d.PublicSite = siteURL(consoleURL)
	r := router.New(d)
	const path = "/api/public/v1/site"
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	var envelope struct {
		Code int
		Data map[string]string
	}
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil || envelope.Code != 200 || len(envelope.Data) != 1 || envelope.Data["console_url"] != consoleURL || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("public configuration = %s, headers=%v", w.Body, w.Header())
	}
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPut, path, nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("public write status = %d", w.Code)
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
