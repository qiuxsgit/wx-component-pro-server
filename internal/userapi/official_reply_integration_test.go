//go:build integration

package userapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/officialreply"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
)

type replyAccess struct{ *scopeData }

func (a replyAccess) Get(_ context.Context, id int64) (*tenant.Tenant, error) {
	return &tenant.Tenant{ID: id, Status: tenant.StatusActive}, nil
}

func TestOfficialReplyAPI(t *testing.T) {
	db := testdb.Open(t)
	ids := testdb.IDGen(t, db, "official_reply")
	const app = "wxreplytest"
	testdb.Exec(t, db, "INSERT INTO tenant(id,name,owner_account_id,created_at,updated_at) VALUES(940961,'test',1,NOW(),NOW())")
	t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM tenant WHERE id=940961") })
	testdb.Exec(t, db, "INSERT INTO authorizer(id,appid,user_name,tenant_id,account_type,created_at,updated_at) VALUES(-961,?,'gh_test',940961,2,NOW(),NOW())", app)
	t.Cleanup(func() {
		testdb.Exec(t, db, "DELETE FROM official_reply WHERE authorizer_appid=?", app)
		testdb.Exec(t, db, "DELETE FROM authorizer WHERE appid=?", app)
	})
	repo := officialreply.NewRepository(db, ids)
	f := newFixture(t)
	f.router = gin.New()
	m := replyAccess{&scopeData{role: tenantperm.RoleUser, owner: 940961}}
	a := New(Deps{Accounts: f.accounts, SMS: f.codes, Cache: f.cache, Sessions: usersession.NewStore(f.cache), Management: m, Ownership: m, Oplog: f.logs})
	legacy := legacyAPI{API: a, OfficialReply: repo}
	legacy.register(f.router.Group("/api/v1"))
	sid := f.loginSMS(t)
	const base = "/tenants/940961/authorizers/" + app + "/auto-reply"
	check := func(method, suffix, body string, want int) string {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1"+base+suffix, strings.NewReader(body))
		req.AddCookie(sid)
		req.Header.Set("X-Workspace-Request", "1")
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, req)
		var res response
		if json.Unmarshal(w.Body.Bytes(), &res) != nil || res.Code != want {
			t.Fatalf("want %d got %s", want, w.Body.String())
		}
		return string(res.Data)
	}
	check("GET", "", "", 404)
	m.assigned = true
	check("GET", "", "", 404)
	testdb.Exec(t, db, "UPDATE authorizer SET account_type=1 WHERE appid=?", app)
	check("GET", "", "", 200)
	check("PUT", "", "{}", 403)
	m.granted = true
	if r, _ := f.request(t, "PUT", base, "{}", sid); r.Code != 400 {
		t.Fatal(r)
	}
	check("PUT", "", "{}", 400)
	const body = `{"version":0,"enabled":true,"rules":[{"name":"开门","enabled":true,"trigger":"exact","keywords":[" hello "],"reply":{"type":"text","content":"九点"}}]}`
	check("PUT", "", body, 200)
	check("PUT", "", body, 409)
	if !strings.Contains(check("GET", "", "", 200), "九点") {
		t.Fatal("missing saved rule")
	}
	if !strings.Contains(check("POST", "/match", `{"kind":"text","value":"Hello","version":1}`, 200), `"index":0`) {
		t.Fatal("preview")
	}
	for _, tc := range []struct {
		tid  int64
		user string
		want int
	}{{940961, "gh_test", 1}, {2, "gh_test", 0}, {940961, "wrong", 0}} {
		cfg, err := repo.Live(t.Context(), tc.tid, app, tc.user)
		if err != nil || len(cfg.Rules) != tc.want {
			t.Fatalf("%+v %v %v", tc, cfg, err)
		}
	}
	check("POST", "/match", `{"kind":"text","value":"hello","version":0}`, 409)
	off := strings.Replace(body, `"version":0,"enabled":true`, `"version":1,"enabled":false`, 1)
	check("PUT", "", off, 200)
	if cfg, err := repo.Live(t.Context(), 940961, app, "gh_test"); err != nil || cfg.Enabled {
		t.Fatal("live after disable", cfg, err)
	}
	if cfg, err := repo.Get(t.Context(), 940961, app); err != nil || cfg.Version != 2 || cfg.Enabled || len(cfg.Rules) != 1 {
		t.Fatal("lost disabled rules", cfg, err)
	}
	// 先恢复启用，确保解绑后无法命中是因为归属失效。
	check("PUT", "", strings.Replace(body, `"version":0`, `"version":2`, 1), 200)
	if _, err := authorizer.NewRepository(db, ids).UnbindOwnership(t.Context(), app, 940961); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Get(t.Context(), 940961, app); !errors.Is(err, tenant.ErrNotFound) {
		t.Fatalf("解绑后读取回复规则：%v", err)
	}
	if cfg, err := repo.Live(t.Context(), 940961, app, "gh_test"); err != nil || cfg.Enabled || len(cfg.Rules) != 0 {
		t.Fatalf("解绑后仍可触发回复：%+v, %v", cfg, err)
	}
}
