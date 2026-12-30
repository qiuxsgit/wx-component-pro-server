package userapi

import (
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-common/accesskey"
	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/openaccount"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
	"github.com/gin-gonic/gin"
)

type mpLoginProbe struct {
	dispatched  *int
	duringWrite func()
	unionProbe
	OpenAccountStore
	calls, recorded, mapped int
	upstream                error
	uid                     string
}

func (p *mpLoginProbe) CheckCode2SessionKey(ctx context.Context, key, app string) (int64, int64, string, error) {
	return p.CheckUnionIDKey(ctx, key, app)
}
func (p *mpLoginProbe) Capture(context.Context, string) (openaccount.Scope, openaccount.Snapshot, error) {
	return p.scope, p.current, nil
}
func (p *mpLoginProbe) SaveMP(_ context.Context, _ openaccount.Scope, _ openaccount.Snapshot, o, u string) error {
	if o == "oA" && u == "uA" {
		p.mapped++
	}
	return nil
}
func (p *mpLoginProbe) RecordMPLogin(_ context.Context, sc openaccount.Scope, o string) error {
	if sc == p.scope && o == "oA" {
		p.recorded++
	}
	if p.duringWrite != nil {
		p.duringWrite()
	}
	return errors.New("private-db-failure")
}
func (p *mpLoginProbe) exchange(_ context.Context, app, code string) (*wxopen.SessionResult, error) {
	p.calls++
	if p.during != nil {
		p.during()
	}
	if app != "wxA" || code != "private-code" {
		return nil, errors.New("bad input")
	}
	return &wxopen.SessionResult{OpenID: "oA", SessionKey: "private-key", UnionID: p.uid}, p.upstream
}
func TestMPLoginIntegration(t *testing.T) {
	box, _ := secretbox.New(strings.Repeat("ab", 32))
	p := &mpLoginProbe{}
	p.enc, _ = box.Seal("secret")
	p.scope = openaccount.Scope{TenantID: 17, AppID: "wxA", Ownership: "11"}
	a := New(Deps{KeyBox: box, Cache: cache.NewLocal(), AccessKeys: p, MPLogin: p, Code2Session: p.exchange})
	r := gin.New()
	a.Register(r.Group("/api/v1"))
	const path = "/api/v1/integration/code2session"
	const body = `{"appid":"wxA","js_code":"private-code"}`
	call := func(input, secret string, want int) {
		t.Helper()
		req := httptest.NewRequest("POST", path, strings.NewReader(input))
		if err := accesskey.NewSigner("ak_test", secret).Sign(req, []byte(input)); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		got := w.Body.String()
		if !strings.Contains(got, `"code":`+strconv.Itoa(want)) || strings.Contains(got, "private-code") || strings.Contains(got, "private-key") != (want == 200) || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal(got)
		}
		if want == 200 {
			req.Body = io.NopCloser(strings.NewReader(input))
			w = httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if !strings.Contains(w.Body.String(), `"code":401`) {
				t.Fatal(w.Body)
			}
		}
	}
	call(body, "secret", 403)
	p.enabled = true
	call(body, "wrong", 401)
	call(`{"appid":"wxA","js_code":"a","js_code":"a"}`, "secret", 400)
	call(`{"appid":"wxA","js_code":" "}`, "secret", 400)
	if p.calls != 0 {
		t.Fatal("consumed code")
	}
	call(body, "secret", 200)
	p.uid = "uA"
	p.current = openaccount.Snapshot{State: "bound", BindingID: "7", OpenAppID: "A"}
	call(body, "secret", 200)
	p.during = func() { p.scope.Ownership = "new" }
	call(body, "secret", 409)
	p.during = func() { p.enabled = false }
	call(body, "secret", 403)
	p.enabled, p.during = true, nil
	for code, want := range map[int]int{40029: 400, 45011: 429, 61003: 403, 999: 502} {
		p.upstream = &wxopen.APIError{ErrCode: code, ErrMsg: "private-code"}
		call(body, "secret", want)
	}
	if p.recorded != 2 || p.mapped != 1 || p.calls != 8 {
		t.Fatal(p.recorded, p.mapped, p.calls)
	}
	p.upstream = nil
	p.duringWrite = func() { p.scope.Ownership = "transferred" }
	call(body, "secret", 409)
	p.duringWrite = func() { p.enabled = false }
	call(body, "secret", 403)
}

func (p *mpLoginProbe) ListMPUsers(_ context.Context, sc openaccount.Scope, o string, page, size int) (openaccount.MPUsers, error) {
	if p.dispatched != nil {
		(*p.dispatched)++
		return openaccount.MPUsers{}, nil
	}
	if sc != p.scope || o != "oA" || page != 2 || size != 10 {
		return openaccount.MPUsers{}, errors.New("invalid query")
	}
	return openaccount.MPUsers{Total: 1, Items: []openaccount.MPUser{{OpenID: o, UnionID: "uA", ExchangeCount: 3}}}, nil
}
func TestMPUserList(t *testing.T) {
	p := &mpLoginProbe{}
	p.scope = openaccount.Scope{TenantID: 17, AppID: "wxA", Ownership: "11"}
	a := New(Deps{OpenGroups: p, MPLogin: p})
	for input, want := range map[string]string{`{"page":2,"page_size":10,"openid":"oA"}`: `"unionid":"uA"`, `{"page_size":101}`: `"code":400`, `{"page":-1}`: `"code":400`} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Set("tenant.membership", &tenant.Membership{Tenant: tenant.Tenant{ID: 17}})
		c.Params = gin.Params{{Key: "appid", Value: "wxA"}}
		c.Request = httptest.NewRequest("POST", "/", strings.NewReader(input))
		a.listMPUsers(c)
		if !strings.Contains(w.Body.String(), want) {
			t.Fatal(w.Body)
		}
	}
}
