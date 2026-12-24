package adminapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mcp"
)

type testMCPTokenStore struct{}

func (testMCPTokenStore) ListTokens(context.Context) ([]mcp.TokenView, error) {
	return []mcp.TokenView{{ID: 9007199254740993, Version: 1}}, nil
}

func (testMCPTokenStore) IssueToken(_ context.Context, owner int64, input mcp.TokenInput) (mcp.IssuedToken, error) {
	if owner == 0 || input.Permissions == nil || len(input.Permissions) != 0 {
		return mcp.IssuedToken{}, mcp.ErrTokenInput
	}
	return mcp.IssuedToken{TokenView: mcp.TokenView{ID: 9007199254740993, Version: 1}, Secret: "fixture-secret"}, nil
}

func (testMCPTokenStore) RevokeToken(_ context.Context, id, ver int64) (mcp.TokenView, error) {
	if ver != 1 {
		return mcp.TokenView{}, mcp.ErrTokenChanged
	}
	return mcp.TokenView{ID: id, Version: 2, Status: "revoked"}, nil
}

func TestMCPTokenAdminRoutes(t *testing.T) {
	const path = "/api/admin/v1/platform/mcp-tokens"
	check := func(w *httptest.ResponseRecorder, code int, hasSecret bool) {
		t.Helper()
		var out struct{ Code int }
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Code != code {
			t.Fatalf("unexpected response: code=%d, decode error=%v; want %d", out.Code, err, code)
		}
		if (strings.Contains(w.Body.String(), "fixture-secret")) != hasSecret {
			t.Fatal("wrong secret visibility")
		}
	}
	for _, role := range []adminuser.Role{adminuser.RoleOwner, adminuser.RoleAdmin} {
		t.Run(string(role), func(t *testing.T) {
			r := newTestRouter(t, testEnv{initialized: true, loggedIn: true, adminRole: role, mcpTokens: testMCPTokenStore{}})
			w := doAuthed(r, http.MethodPost, path, `{"label":"test","permissions":[]}`)
			check(w, 201, true)
			if w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), `"id":"9007199254740993"`) {
				t.Fatal("creation response must be non-cacheable and preserve ID precision")
			}
			list := doAuthed(r, http.MethodGet, path, "")
			check(list, 200, false)
			if !strings.Contains(list.Body.String(), `"key":"ai.read"`) || strings.Contains(list.Body.String(), `"bit":`) {
				t.Fatal("permission catalog must use string keys")
			}
			check(doAuthed(r, http.MethodPost, path, `{"label":"bad","permissions":1}`), 400, false)
			check(doAuthed(r, http.MethodPut, path+"/9007199254740993", `{"ver":1,"permissions":16}`), 400, false)
			check(doAuthed(r, http.MethodPut, path+"/9007199254740993", `{"ver":1,"permissions":["ai.read"]}`), 200, false)
			check(doAuthed(r, http.MethodPut, path+"/9007199254740993", `{"ver":2,"permissions":["ai.read"]}`), 409, false)
			check(doAuthed(r, http.MethodPut, path+"/9007199254740993", `{"ver":1}`), 400, false)
			check(doAuthed(r, http.MethodPost, path+"/9007199254740993/revoke", `{"ver":2}`), 409, false)
			check(doAuthed(r, http.MethodPost, path+"/9007199254740993/revoke", `{"ver":1}`), 200, false)
			anonymous := httptest.NewRecorder()
			r.ServeHTTP(anonymous, httptest.NewRequest(http.MethodGet, path, nil))
			check(anonymous, 401, false)
		})
	}
}

func (testMCPTokenStore) UpdateToken(_ context.Context, id, ver int64, keys []string) (mcp.TokenView, error) {
	if ver != 1 {
		return mcp.TokenView{}, mcp.ErrTokenChanged
	}
	return mcp.TokenView{ID: id, Version: 2, Permissions: keys}, nil
}
