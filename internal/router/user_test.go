package router_test

import (
	"net/http"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/router"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/userapi"
)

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
