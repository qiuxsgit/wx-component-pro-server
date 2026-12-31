package userapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-common/accesskey"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/openaccount"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

const testOAKey = "ak_oa_test"
const testOASecret = "test-only OA secret"

func TestOAIntegrationScope(t *testing.T) {
	for _, tc := range []struct {
		name, key, secret string
		tid               string
		typeID, status    int8
		funcIDs           []int
		code              int
		binding           string
	}{
		{"valid", testOAKey, testOASecret, "1", 1, 1, []int{4}, 200, "fixture-binding"},
		{"wrong secret", testOAKey, "test-only wrong secret", "1", 1, 1, []int{4}, 401, "fixture-binding"},
		{"other key", "ak_workspace", testOASecret, "1", 1, 1, []int{4}, 401, "fixture-binding"},
		{"wrong owner", testOAKey, testOASecret, "2", 1, 1, []int{4}, 403, "fixture-binding"},
		{"not OA", testOAKey, testOASecret, "1", 2, 1, []int{4}, 403, "fixture-binding"},
		{"revoked", testOAKey, testOASecret, "1", 1, 0, []int{4}, 403, "fixture-binding"},
		{"stale ownership", testOAKey, testOASecret, "1", 1, 1, []int{4}, 403, ""},
		{"former binding", testOAKey, testOASecret, "1", 1, 1, []int{4}, 403, "new-binding"},
		{"missing web scope", testOAKey, testOASecret, "1", 1, 1, []int{1}, 403, "fixture-binding"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stores := &oaTestStores{row: authorizer.Profile{AppID: "wx_a", AccountType: tc.typeID, AuthStatus: tc.status, FuncIDs: tc.funcIDs}, binding: tc.binding}
			r := gin.New()
			New(Deps{Management: stores, Ownership: stores, Cache: cache.NewLocal(), OA: OAIntegration{Key: testOAKey, Secret: testOASecret, Profiles: stores, Platform: stores}}).Register(r.Group("/api/v1"))
			body := `{"tenant_id":"` + tc.tid + `","appid":"wx_a","capability":"jssdk","binding":"fixture-binding"}`
			const path = "/api/v1/internal/oa/authorizer-token"
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
			if err := accesskey.NewSigner(tc.key, tc.secret).Sign(req, []byte(body)); err != nil {
				t.Fatal(err)
			}
			call := func(want int) {
				t.Helper()
				w := httptest.NewRecorder()
				replay := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
				replay.Header = req.Header.Clone()
				r.ServeHTTP(w, replay)
				var envelope response
				if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil || envelope.Code != want {
					t.Fatalf("expected %d, got %d %s", want, w.Code, w.Body.String())
				}
			}
			call(tc.code)
			if tc.code == 200 {
				call(401)
				if stores.tokens != 1 {
					t.Fatalf("token calls = %d", stores.tokens)
				}
			} else if stores.tokens != 0 {
				t.Fatal("denied request reached the token provider")
			}
		})
	}
}

func TestOASite(t *testing.T) {
	r := gin.New()
	icon := "https://example.com/logo.png"
	New(Deps{Cache: cache.NewLocal(), OA: OAIntegration{Key: testOAKey, Secret: testOASecret,
		PublicSite: func(context.Context) (platformsetting.PublicSite, error) {
			return platformsetting.PublicSite{PlatformName: "示例", IconURL: &icon}, nil
		},
	}}).Register(r.Group("/api/v1"))
	for _, signed := range []bool{false, true} {
		req := httptest.NewRequest("POST", "/api/v1/internal/oa/site", strings.NewReader("{}"))
		if signed {
			if err := accesskey.NewSigner(testOAKey, testOASecret).Sign(req, []byte("{}")); err != nil {
				t.Fatal(err)
			}
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var res response
		if json.Unmarshal(w.Body.Bytes(), &res) != nil || !signed && res.Code != 401 ||
			signed && (res.Code != 200 || !strings.Contains(string(res.Data), icon)) {
			t.Fatalf("unexpected site response %s", w.Body.String())
		}
	}
}

func testConsoleOrigins(context.Context) (platformsetting.ConsoleOrigins, error) {
	return platformsetting.ConsoleOrigins{Console: "https://console.example.com", OA: "https://oa.example.com"}, nil
}

func testOAReference(t *testing.T, api *API, session string) string {
	t.Helper()
	origins, _ := testConsoleOrigins(t.Context())
	ref, err := api.oaReference(t.Context(), origins, session)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

func TestOAWorkspaceDisplay(t *testing.T) {
	f := newFixture(t)
	cookie := f.loginSMS(t)
	f.request(t, http.MethodPut, "/auth/nickname", `{"nickname":"小周"}`, cookie)
	stores := &oaTestStores{row: authorizer.Profile{AppID: "wx_a", AccountType: 1, AuthStatus: 1, ServiceType: 2, RawInfo: []byte(`{"verify_type_info":{"id":0}}`), HeadImg: "https://example.com/head"}, binding: "current"}
	r := gin.New()
	api := New(Deps{Accounts: f.accounts, Management: stores, Ownership: stores, Cache: f.cache, Sessions: usersession.NewStore(f.sessionCache),
		OA: OAIntegration{Key: testOAKey, Secret: testOASecret, Profiles: stores, Platform: stores, Origins: testConsoleOrigins},
	})
	api.Register(r.Group("/api/v1"))
	body := `{"tenant_id":"1","appid":"wx_a","session":"` + testOAReference(t, api, cookie.Value) + `"}`
	req := httptest.NewRequest("POST", "/api/v1/internal/oa/session", strings.NewReader(body))
	if err := accesskey.NewSigner(testOAKey, testOASecret).Sign(req, []byte(body)); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	for _, field := range []string{`"service_account":true`, `"verified":true`, `"nickname":"小周"`, `"phone_masked":"138****0000"`, `"workspace_name":"测试空间"`, `"head_img":"https://example.com/head"`} {
		if !strings.Contains(w.Body.String(), field) || strings.Contains(w.Body.String(), phone) {
			t.Errorf("unexpected OA display data for %s", field)
		}
	}
}

func TestOAOperatorScope(t *testing.T) {
	f := newFixture(t)
	cookie := f.loginSMS(t)
	stores := &oaTestStores{row: authorizer.Profile{AppID: "wx_a", AccountType: 1, AuthStatus: 1}, binding: "fixture-binding"}
	f.router = gin.New()
	New(Deps{Accounts: f.accounts, Management: stores, Ownership: stores, Cache: f.cache,
		Sessions: usersession.NewStore(f.sessionCache), OA: OAIntegration{Key: testOAKey, Secret: testOASecret, Profiles: stores, Platform: stores},
	}).Register(f.router.Group("/api/v1"))
	const path = "/tenants/1/authorizers/wx_a/oa-entry"
	if res, _ := f.request(t, http.MethodGet, path, "", nil); res.Code != 401 {
		t.Fatalf("anonymous entry = %+v", res)
	}
	if res, _ := f.request(t, http.MethodGet, path, "", cookie); res.Code != 200 || !strings.Contains(string(res.Data), `"enabled":false`) {
		t.Fatalf("entry = %+v", res)
	}
	if res, _ := f.request(t, http.MethodGet, "/tenants/2/authorizers/wx_a/oa-entry", "", cookie); res.Code != 404 {
		t.Fatalf("cross-workspace entry = %+v", res)
	}
}

type oaTestStores struct {
	ManagementStore
	row     authorizer.Profile
	tokens  int
	binding string
}

func (s *oaTestStores) Get(_ context.Context, id int64) (*tenant.Tenant, error) {
	return &tenant.Tenant{ID: id, Name: "测试空间", Status: tenant.StatusActive}, nil
}
func (s *oaTestStores) GetMember(context.Context, int64, int64) (*tenant.Member, error) {
	return &tenant.Member{Role: tenantperm.RoleOwner}, nil
}
func (s *oaTestStores) TenantOf(context.Context, string) (*int64, error) {
	id := int64(1)
	return &id, nil
}
func (s *oaTestStores) GetProfile(context.Context, string) (*authorizer.Profile, error) {
	return &s.row, nil
}
func (s *oaTestStores) ListOAProfiles(context.Context, int64, *int64) ([]authorizer.TenantSummary, error) {
	return []authorizer.TenantSummary{{Summary: authorizer.Summary{AppID: s.row.AppID, AccountType: s.row.AccountType, AuthStatus: s.row.AuthStatus, HeadImg: s.row.HeadImg}}}, nil
}
func (s *oaTestStores) Ready(context.Context) error { return nil }
func (s *oaTestStores) ComponentAppID() string      { return "wx_component" }
func (s *oaTestStores) OAAuthorizerToken(context.Context, string) (string, error) {
	s.tokens++
	return "test-token", nil
}

func (s *oaTestStores) OABinding(_ context.Context, tid int64, appID string) (string, error) {
	if tid != 1 || appID != s.row.AppID || s.binding == "" {
		return "", authorizer.ErrNotFound
	}
	return s.binding, nil
}

func TestOAIdentityMismatchSubCode(t *testing.T) {
	wx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/sns/userinfo" {
			_, _ = w.Write([]byte(`{"openid":"other-identity"}`))
			return
		}
		_, _ = w.Write([]byte(`{"openid":"first-identity","access_token":"test-token","scope":"snsapi_userinfo"}`))
	}))
	defer wx.Close()
	client := wxopen.NewClient(wxopen.WithBaseURL(wx.URL))
	stores := &oaTestStores{row: authorizer.Profile{AppID: "wx_a", AccountType: 1, AuthStatus: 1, FuncIDs: []int{4}}, binding: "fixture-binding"}
	r := gin.New()
	New(Deps{Cache: cache.NewLocal(), Management: stores, Ownership: stores, OA: OAIntegration{
		Key: testOAKey, Secret: testOASecret, Profiles: stores, Platform: stores,
		Exchange: func(ctx context.Context, appID, code string) (wxopen.OfficialIdentity, error) {
			return client.OfficialOAuthIdentity(ctx, appID, code, "wx_component", "test-token")
		},
	}}).Register(r.Group("/api/v1"))
	const body = `{"tenant_id":"1","appid":"wx_a","binding":"fixture-binding","code":"test-code"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/internal/oa/oauth-exchange", strings.NewReader(body))
	if err := accesskey.NewSigner(testOAKey, testOASecret).Sign(req, []byte(body)); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var res response
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || res.Code != 502 || res.SubCode != 50201 || strings.Contains(w.Body.String(), "identity") {
		t.Fatalf("unexpected identity error: %d/%d, %v", res.Code, res.SubCode, err)
	}
}

func TestOperationsTokenWithoutWebPermission(t *testing.T) {
	stores := &oaTestStores{row: authorizer.Profile{AppID: "wx_a", AccountType: 1, AuthStatus: 1, FuncIDs: []int{11}}, binding: "current"}
	router := gin.New()
	invalidated := 0
	api := New(Deps{Cache: cache.NewLocal(), OA: OAIntegration{Key: testOAKey, Secret: testOASecret, Profiles: stores, Platform: stores,
		Invalidate: func(_ context.Context, app string) error {
			if app != "wx_a" {
				t.Error("wrong account")
			}
			invalidated++
			return nil
		}}})
	api.Register(router.Group("/api/v1"))
	for _, tc := range []struct {
		binding string
		refresh bool
		want    int
	}{{"old", true, 403}, {"", false, 403}, {"current", true, 200}, {"current", false, 200}} {
		body, _ := json.Marshal(gin.H{"tenant_id": "1", "appid": "wx_a", "capability": "operations", "binding": tc.binding, "invalidate": tc.refresh})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/internal/oa/authorizer-token", strings.NewReader(string(body)))
		if err := accesskey.NewSigner(testOAKey, testOASecret).Sign(req, body); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		var res response
		if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || res.Code != tc.want {
			t.Errorf("token status %d want %d", res.Code, tc.want)
		}
	}
	if invalidated != 1 || stores.tokens != 1 {
		t.Fatal("wrong token calls")
	}
	for _, suffix := range []string{"content/platform-drafts", "auto-reply", "menu/save", "content/ai", "ai"} {
		req := httptest.NewRequest("POST", "/api/v1/tenants/1/authorizers/wx_a/"+suffix, nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != 404 {
			t.Errorf("old provider endpoint still registered: %s", suffix)
		}
	}
}

type ipBlockedPlatform struct{ *oaTestStores }

func (ipBlockedPlatform) OAAuthorizerToken(context.Context, string) (string, error) {
	return "", fmt.Errorf("component token: %w", &wxopen.APIError{ErrCode: 61004, ErrMsg: "requestIP: 192.0.2.1 rid: sensitive"})
}

func TestOATokenIPDenied(t *testing.T) {
	stores := &oaTestStores{row: authorizer.Profile{AppID: "wx_a", AccountType: 1, AuthStatus: 1}, binding: "current"}
	r := gin.New()
	New(Deps{Cache: cache.NewLocal(), OA: OAIntegration{Key: testOAKey, Secret: testOASecret, Profiles: stores, Platform: ipBlockedPlatform{stores}}}).Register(r.Group("/api/v1"))
	body := `{"tenant_id":"1","appid":"wx_a","binding":"current","capability":"operations"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/internal/oa/authorizer-token", strings.NewReader(body))
	if err := accesskey.NewSigner(testOAKey, testOASecret).Sign(req, []byte(body)); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var got response
	if json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Code != 502 || got.SubCode != 50202 || strings.Contains(w.Body.String(), "192.0.2.1") || strings.Contains(w.Body.String(), "sensitive") {
		t.Fatal("missing sanitized IP restriction code")
	}
}

type oaTaskStore struct {
	*oaTestStores
	assigned, removed bool
	keys              []tenantperm.Key
}

func (s *oaTaskStore) GetMember(context.Context, int64, int64) (*tenant.Member, error) {
	if s.removed {
		return nil, tenant.ErrNotFound
	}
	return &tenant.Member{Role: tenantperm.RoleUser}, nil
}
func (s *oaTaskStore) HasMemberAuthorizer(context.Context, int64, int64, string) (bool, error) {
	return s.assigned, nil
}
func (s *oaTaskStore) RolePermissions(context.Context, int64, tenantperm.Role) ([]tenantperm.Key, error) {
	return s.keys, nil
}

func TestOATaskAccess(t *testing.T) {
	accounts := &fakeAccounts{row: &account.Account{ID: 7, Status: account.StatusActive, Nickname: "任务创建人"}}
	st := &oaTaskStore{oaTestStores: &oaTestStores{row: authorizer.Profile{AppID: "wx_a", AccountType: 1, ServiceType: 2, FuncIDs: []int{7}, AuthStatus: 1, RawInfo: []byte(`{"verify_type_info":{"id":0}}`)}, binding: "current"}, assigned: true, keys: []tenantperm.Key{"oa.mass.send"}}
	router := gin.New()
	New(Deps{OpenAccounts: &openProbe{}, Accounts: accounts, Management: st, Ownership: st, Cache: cache.NewLocal(), OA: OAIntegration{Key: testOAKey, Secret: testOASecret, Profiles: st, Platform: st}}).Register(router.Group("/api/v1"))
	call := func(endpoint, tid, binding string, want int) string {
		t.Helper()
		body := fmt.Sprintf(`{"tenant_id":"%s","user_id":"7","appid":"wx_a","binding":"%s","capability":"operations"}`, tid, binding)
		req := httptest.NewRequest("POST", "/api/v1/internal/oa/"+endpoint, strings.NewReader(body))
		if err := accesskey.NewSigner(testOAKey, testOASecret).Sign(req, []byte(body)); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		var resp response
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp.Code != want || w.Header().Get("Set-Cookie") != "" {
			t.Fatalf("want %d, got %s", want, w.Body.String())
		}
		return string(resp.Data)
	}
	result := call("task-access", "1", "current", 200)
	for _, value := range []string{`"open_account":{"state":"unbound"`, `"actor":"任务创建人"`, `"operator_id":"7"`, `"permissions":["oa.mass.send"]`, `"func_ids":[7]`, `"binding":"current"`, `"service_account":true`, `"verified":true`} {
		if !strings.Contains(result, value) {
			t.Errorf("missing %s from %s", value, result)
		}
	}
	if strings.Contains(result, "session") {
		t.Error("returned session data")
	}
	info := call("account", "1", "current", 200)
	if !strings.Contains(info, `"open_account":{"state":"unbound"`) || !strings.Contains(info, `"verified":true`) || !strings.Contains(info, `"func_ids":[7]`) || strings.Contains(info, "permissions") {
		t.Error(info)
	}
	st.keys = nil
	st.row.RawInfo = nil
	st.row.ServiceType = 0
	result = call("task-access", "1", "current", 200)
	if !strings.Contains(result, `"permissions":[]`) || !strings.Contains(result, `"verified":false`) || !strings.Contains(result, `"service_account":false`) {
		t.Error(result)
	}
	call("task-access", "2", "current", 404)
	call("task-access", "1", "former", 403)
	call("task-access", "1", "", 403)
	st.row.AuthStatus = 0
	call("task-access", "1", "current", 403)
	st.row.AuthStatus = 1
	st.assigned = false
	call("task-access", "1", "current", 404)
	st.assigned = true
	st.removed = true
	call("task-access", "1", "current", 404)
	st.removed = false
	accounts.row.Status = account.StatusDisabled
	call("task-access", "1", "current", 403)
}
func TestOASyncAccountsSigned(t *testing.T) {
	r := gin.New()
	New(Deps{Cache: cache.NewLocal(), OA: OAIntegration{Key: testOAKey, Secret: testOASecret, SyncAccounts: func(_ context.Context, after string) ([]authorizer.SyncAccount, error) {
		if after != "wx0" {
			t.Fatal(after)
		}
		return []authorizer.SyncAccount{{TenantID: 42, AppID: "wx1", Binding: "bound"}}, nil
	}}}).Register(r.Group("/api/v1"))
	for _, signed := range []bool{false, true} {
		body := []byte(`{"after":"wx0"}`)
		req := httptest.NewRequest("POST", "/api/v1/internal/oa/sync-accounts", strings.NewReader(string(body)))
		if signed {
			if err := accesskey.NewSigner(testOAKey, testOASecret).Sign(req, body); err != nil {
				t.Fatal(err)
			}
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var res response
		if json.Unmarshal(w.Body.Bytes(), &res) != nil || !signed && res.Code != 401 || signed && (res.Code != 200 || !strings.Contains(string(res.Data), `"binding":"bound"`)) {
			t.Fatal(w.Body)
		}
	}
}

type oaSnapshotProbe struct {
	OpenAccountService
	snap openaccount.Snapshot
}

func (p *oaSnapshotProbe) Current(_ context.Context, sc openaccount.Scope) (openaccount.Snapshot, error) {
	if sc.TenantID != 1 || sc.AppID != "wx_a" || sc.Ownership != "fixture-binding" {
		return openaccount.Snapshot{}, tenant.ErrForbidden
	}
	return p.snap, nil
}
func TestOAUnionIDExchange(t *testing.T) {
	for _, tc := range []struct {
		state  string
		change bool
		want   int
	}{
		{"pending", false, 409}, {"bound", true, 409}, {"bound", false, 200}, {"unmanaged", false, 200}, {"unbound", false, 200},
	} {
		stores := &oaTestStores{row: authorizer.Profile{AppID: "wx_a", AccountType: 1, AuthStatus: 1, FuncIDs: []int{4}}, binding: "fixture-binding"}
		p := &oaSnapshotProbe{snap: openaccount.Snapshot{State: tc.state, BindingID: "7"}}
		r := gin.New()
		New(Deps{OpenAccounts: p, Cache: cache.NewLocal(), Management: stores, Ownership: stores, OA: OAIntegration{Key: testOAKey, Secret: testOASecret, Profiles: stores, Platform: stores, Exchange: func(context.Context, string, string) (wxopen.OfficialIdentity, error) {
			if tc.state == "pending" {
				t.Fatal("pending reached exchange")
			}
			if tc.change {
				p.snap.BindingID = "8"
			}
			return wxopen.OfficialIdentity{OpenID: "oA"}, nil
		}}}).Register(r.Group("/api/v1"))
		const body = `{"tenant_id":"1","appid":"wx_a","binding":"fixture-binding","code":"test-code"}`
		req := httptest.NewRequest("POST", "/api/v1/internal/oa/oauth-exchange", strings.NewReader(body))
		if err := accesskey.NewSigner(testOAKey, testOASecret).Sign(req, []byte(body)); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var res response
		if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || res.Code != tc.want || (tc.want == 200 && (!strings.Contains(w.Body.String(), `"open_account":{"state":"`+tc.state+`"`) || !strings.Contains(w.Body.String(), `"openid":"oA"`))) {
			t.Fatal(tc, w.Body)
		}
	}
}

type workspaceStore struct {
	*oaTestStores
	role           tenantperm.Role
	assigned, edit bool
	err            error
}

func (s *workspaceStore) GetMember(_ context.Context, tid, uid int64) (*tenant.Member, error) {
	if tid != 1 || s.role == 0 {
		return nil, tenant.ErrNotMember
	}
	if uid == 88 {
		return &tenant.Member{Role: tenantperm.RoleUser}, nil
	}
	return &tenant.Member{Role: s.role}, nil
}

func (s *workspaceStore) RolePermissions(context.Context, int64, tenantperm.Role) ([]tenantperm.Key, error) {
	if s.edit {
		return []tenantperm.Key{tenantperm.OfficialContentManage}, nil
	}
	return nil, nil
}
func (s *workspaceStore) ListOAProfiles(_ context.Context, _ int64, uid *int64) ([]authorizer.TenantSummary, error) {
	if uid != nil && s.err != nil {
		return nil, s.err
	}
	if uid != nil && !s.assigned {
		return nil, nil
	}
	return []authorizer.TenantSummary{{Binding: "1234567", Summary: authorizer.Summary{AppID: "wx_a", AccountType: 1, AuthStatus: 1}}}, nil
}

type workspaceAccounts struct{ *fakeAccounts }

func (a workspaceAccounts) GetByID(ctx context.Context, id int64) (*account.Account, error) {
	if id == 88 {
		return &account.Account{ID: id, Status: account.StatusActive}, nil
	}
	return a.fakeAccounts.GetByID(ctx, id)
}

func TestWorkspaceSession(t *testing.T) {
	f := newFixture(t)
	cookie := f.loginSMS(t)
	st := &workspaceStore{oaTestStores: &oaTestStores{}, role: tenantperm.RoleUser, edit: true}
	r := gin.New()
	a := New(Deps{Accounts: workspaceAccounts{f.accounts}, Management: st, Cache: f.cache, Sessions: usersession.NewStore(f.sessionCache), OA: OAIntegration{Key: testOAKey, Secret: testOASecret, Profiles: st, Origins: testConsoleOrigins}})
	a.Register(r.Group("/api/v1"))
	ref := testOAReference(t, a, cookie.Value)
	check := func(tid, creator string, want int, expected string) {
		t.Helper()
		body := fmt.Sprintf(`{"tenant_id":"%s","session":"%s","creator_id":"%s"}`, tid, ref, creator)
		req := httptest.NewRequest("POST", "/api/v1/internal/oa/workspace-session", strings.NewReader(body))
		if err := accesskey.NewSigner(testOAKey, testOASecret).Sign(req, []byte(body)); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var res response
		if json.Unmarshal(w.Body.Bytes(), &res) != nil || res.Code != want || !strings.Contains(string(res.Data), expected) {
			t.Fatalf("want %d %s got %s", want, expected, w.Body.String())
		}
	}
	check("2", "", 404, "")
	check("1", "", 200, `"accounts":[]`)
	check("1", "99", 403, "")
	st.assigned = true
	check("1", "", 200, `"binding":"1234567"`)
	st.role = tenantperm.RoleAdmin
	check("1", "99", 200, `"can_take_over":true`)
	check("1", "88", 200, `"can_take_over":false`)
	st.assigned = false
	check("1", "88", 200, `"can_take_over":true`)
	st.err = fmt.Errorf("lookup unavailable")
	check("1", "88", 500, "")
	st.edit = false
	check("1", "99", 403, "")
	st.role = 0
	check("1", "", 404, "")
}

func TestWorkspaceAuditRequiresExplicitAction(t *testing.T) {
	f := newFixture(t)
	cookie := f.loginSMS(t)
	st := &workspaceStore{oaTestStores: &oaTestStores{}, role: tenantperm.RoleUser, edit: true}
	r := gin.New()
	a := New(Deps{Accounts: workspaceAccounts{f.accounts}, Management: st, Cache: f.cache, Sessions: usersession.NewStore(f.sessionCache), Oplog: f.logs, OA: OAIntegration{Key: testOAKey, Secret: testOASecret, Profiles: st, Origins: testConsoleOrigins}})
	a.Register(r.Group("/api/v1"))
	ref := testOAReference(t, a, cookie.Value)
	for _, tc := range []struct {
		action, app string
		want        int
	}{
		{"oa.topic.create", "", 200}, {"oa.topic.update", "", 200}, {"oa.topic.create", "wx1", 403}, {"oa.plan.start", "", 403}, {"oa.plan.date", "wx1", 403}, {"oa.other", "", 403}, {"oa.workspace.denied", "", 403},
	} {
		body := fmt.Sprintf(`{"tenant_id":"1","session":"%s","appid":"%s","Action":"%s","Code":200}`, ref, tc.app, tc.action)
		req := httptest.NewRequest("POST", "/api/v1/internal/oa/audit", strings.NewReader(body))
		if err := accesskey.NewSigner(testOAKey, testOASecret).Sign(req, []byte(body)); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var res response
		if json.Unmarshal(w.Body.Bytes(), &res) != nil || res.Code != tc.want {
			t.Errorf("%v: %s", tc, w.Body)
		}
	}
	if len(f.logs.rows) != 2 || f.logs.rows[0].Target.AppID != "" || *f.logs.rows[0].Target.TenantID != 1 {
		t.Fatal(f.logs.rows)
	}
}
