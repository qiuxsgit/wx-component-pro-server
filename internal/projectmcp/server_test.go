package projectmcp

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
)

func TestProjectBearer(t *testing.T) {
	h := New(&project.Store{}, nil, func(context.Context) (string, error) { return "https://workspace.example", nil })
	for _, test := range []struct {
		host, origin, auth string
		code               int
	}{
		{"evil.example", "", "", 403}, {"workspace.example", "https://evil.example", "", 403},
		{"workspace.example", "", "", 401}, {"workspace.example", "", "Bearer wxcp_mcp_other", 401}} {
		r := httptest.NewRequest("POST", "https://"+test.host+"/api/v1/mcp", nil)
		if test.origin != "" {
			r.Header.Set("Origin", test.origin)
		}
		if test.auth != "" {
			r.Header.Set("Authorization", test.auth)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != test.code {
			t.Fatalf("%+v got %d", test, w.Code)
		}
	}
}

func TestProjectMCPFollowsConsoleURL(t *testing.T) {
	const oldURL = "https://workspace.example"
	const newURL = "https://console.example:8443"
	origin := oldURL
	var readErr error
	h := New(&project.Store{}, nil, func(context.Context) (string, error) { return origin, readErr })
	check := func(target, source string, want int) {
		t.Helper()
		req := httptest.NewRequest("POST", target+"/api/v1/mcp", nil)
		if source != "" {
			req.Header.Set("Origin", source)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("console=%q target=%q source=%q: got %d want %d", origin, target, source, w.Code, want)
		}
	}
	// 无令牌时，401 表示已经通过来源校验。
	check(oldURL, oldURL, 401)
	origin = newURL
	check(oldURL, "", 403)
	check(newURL, oldURL, 403)
	check("https://console.example", "", 403)
	check(newURL, newURL, 401)
	check(newURL, "", 401)
	readErr = errors.New("settings unavailable")
	check(newURL, "", 503)
	readErr = nil
	origin = ""
	check(newURL, "", 503)
}
