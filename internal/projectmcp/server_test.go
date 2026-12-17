package projectmcp

import (
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"net/http/httptest"
	"testing"
)

func TestProjectBearer(t *testing.T) {
	h := New(&project.Store{}, nil, "https://workspace.example")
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
