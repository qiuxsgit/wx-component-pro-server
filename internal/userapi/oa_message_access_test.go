package userapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-common/accesskey"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
	"github.com/gin-gonic/gin"
)

type messageScope struct {
	OAMessageStore
	revoked, denySend, denyTarget bool
}

func (s *messageScope) CheckMessageAdmin(_ context.Context, id int64) error {
	if id != 1 {
		return tenant.ErrForbidden
	}
	return nil
}
func (s *messageScope) CheckMessageKeyID(_ context.Context, tid, key int64, app, kind string) error {
	if s.denySend || tid != 1 || key != 2 || app != "wx_a" || kind != "oa_template" {
		return tenant.ErrForbidden
	}
	return nil
}
func (s *messageScope) CheckKeyAction(_ context.Context, tid, key int64, app string, action tenant.KeyAction) error {
	if s.denyTarget || tid != 1 || key != 2 || app != "wx_mp" || action != tenant.KeyMessageTarget {
		return tenant.ErrForbidden
	}
	return nil
}
func (s *messageScope) CheckKeyMessageTarget(_ context.Context, tid, key int64, app, ownership string) error {
	if s.revoked || tid != 1 || key != 2 || app != "wx_mp" || ownership != "now" {
		return tenant.ErrForbidden
	}
	return nil
}
func TestMessageAccess(t *testing.T) {
	stores := &oaTestStores{row: authorizer.Profile{AppID: "wx_a", AccountType: 1, AuthStatus: 1, ServiceType: 2, RawInfo: []byte(`{"verify_type_info":{"id":0}}`), FuncIDs: []int{7}}, binding: "abc"}
	scope := &messageScope{}
	r := gin.New()
	New(Deps{Cache: cache.NewLocal(), OA: OAIntegration{Key: testOAKey, Secret: testOASecret, Profiles: stores, Platform: stores, Messages: scope}}).Register(r.Group("/api/v1"))
	const b = `{"tenant_id":"1","appid":"wx_a","binding":"abc","source":"access_key","actor_id":"2","kind":"oa_template","action":"send","target_appid":"wx_mp","target_ownership":"now"}`
	check := func(body string, want int) {
		t.Helper()
		req := httptest.NewRequest("POST", "/api/v1/internal/oa/message-access", strings.NewReader(body))
		if err := accesskey.NewSigner(testOAKey, testOASecret).Sign(req, []byte(body)); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var res response
		if json.Unmarshal(w.Body.Bytes(), &res) != nil || res.Code != want {
			t.Fatalf("%d expected: %s", want, w.Body)
		}
	}
	check(b, 200)
	for _, pair := range [][2]string{{"abc", "old"}, {"wx_mp", "other"}, {"now", "then"}, {"send", "delete"}, {"access_key", "admin"}, {"access_key", "unknown"}, {"oa_template", "mp_subscribe"}, {"\"1\"", "\"3\""}} {
		check(strings.Replace(b, pair[0], pair[1], 1), 403)
	}
	scope.denyTarget = true
	check(b, 403)
	check(strings.Replace(b, `,"target_appid":"wx_mp","target_ownership":"now"`, "", 1), 200)
	scope.denyTarget = false
	scope.denySend = true
	check(b, 403)
	scope.denySend = false
	scope.revoked = true
	check(b, 403)
}

type messageMembers struct {
	*oaTestStores
	granted bool
}

func (s *messageMembers) GetMember(context.Context, int64, int64) (*tenant.Member, error) {
	return &tenant.Member{Role: tenantperm.RoleAdmin}, nil
}
func (s *messageMembers) HasPermission(_ context.Context, _ int64, _ tenantperm.Role, key tenantperm.Key) (bool, error) {
	return s.granted && key == tenantperm.OATemplateSend, nil
}
func TestMessageAccessSession(t *testing.T) {
	f := newFixture(t)
	cookie := f.loginSMS(t)
	store := &messageMembers{oaTestStores: &oaTestStores{row: authorizer.Profile{AppID: "wx_a", AccountType: 1, AuthStatus: 1, ServiceType: 2, FuncIDs: []int{7}}, binding: "abc"}, granted: true}
	r := gin.New()
	api := New(Deps{Cache: f.cache, Accounts: f.accounts, Management: store, Ownership: store, Sessions: usersession.NewStore(f.sessionCache), OA: OAIntegration{Key: testOAKey, Secret: testOASecret, Profiles: store, Platform: store, Origins: testConsoleOrigins, Messages: &messageScope{}}})
	api.Register(r.Group("/api/v1"))
	session := testOAReference(t, api, cookie.Value)
	check := func(source, ref string, actor int64, want int) {
		t.Helper()
		body := fmt.Sprintf(`{"tenant_id":"1","appid":"wx_a","binding":"abc","source":"%s","actor_id":"%d","session":"%s","kind":"oa_template","action":"send"}`, source, actor, ref)
		req := httptest.NewRequest("POST", "/api/v1/internal/oa/message-access", strings.NewReader(body))
		if err := accesskey.NewSigner(testOAKey, testOASecret).Sign(req, []byte(body)); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var res response
		if json.Unmarshal(w.Body.Bytes(), &res) != nil || res.Code != want {
			t.Fatalf("%d expected: %s", want, w.Body)
		}
	}
	uid := f.accounts.row.ID
	check("session", session, uid, 200)
	check("session", session, uid+1, 403)
	check("session", "", uid, 403)
	check("admin", session, 1, 403)
	check("admin", "", 1, 200)
	store.granted = false
	check("session", session, uid, 403)
}
