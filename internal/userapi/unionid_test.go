package userapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-common/accesskey"
	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaclient"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/openaccount"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tokenaudit"
	"github.com/gin-gonic/gin"
)

type unionProbe struct {
	AccessKeyStore
	OpenAccountService
	enabled         bool
	enc             string
	scope           openaccount.Scope
	before, current openaccount.Snapshot
	result          oaclient.UnionIDResult
	during          func()
	refreshErr      error
}

func (p *unionProbe) CheckAccessKey(context.Context, string, string) (int64, string, error) {
	return 5, p.enc, nil
}
func (p *unionProbe) Token(context.Context, string) (string, error) { return "issued", nil }
func (p *unionProbe) CheckUnionIDKey(_ context.Context, key, app string) (int64, int64, string, error) {
	if !p.enabled || key != "ak_test" || app != "wxA" {
		return 0, 0, "", tenant.ErrForbidden
	}
	return 5, 17, p.enc, nil
}
func (p *unionProbe) Resolve(context.Context, string) (openaccount.Scope, error) { return p.scope, nil }
func (p *unionProbe) Apply(_ context.Context, sc openaccount.Scope, in openaccount.Change) (openaccount.Snapshot, error) {
	if sc != p.scope || in.Action != "refresh" {
		return openaccount.Snapshot{}, openaccount.ErrChanged
	}
	*in.AuditBefore = p.before
	return p.current, p.refreshErr
}
func (p *unionProbe) VerifyUnionID(_ context.Context, sc openaccount.Scope, b openaccount.Snapshot) error {
	if sc != p.scope || b != p.current {
		return openaccount.ErrChanged
	}
	return nil
}
func (p *unionProbe) LookupMP(_ context.Context, sc openaccount.Scope, b openaccount.Snapshot, id string) (string, error) {
	if sc != p.scope || b != p.current || id != "oPrivate" {
		return "", openaccount.ErrChanged
	}
	return p.result.UnionID, nil
}
func (p *unionProbe) UnionID(_ context.Context, in oaclient.UnionIDRequest) (oaclient.UnionIDResult, error) {
	if in.TenantID != "17" || in.AppID != "wxA" || in.Ownership != "11" || in.BindingID != "2" || in.OpenAppID != "wxOpen" || in.OpenID != "oPrivate" {
		return oaclient.UnionIDResult{}, errors.New("bad scope")
	}
	if p.during != nil {
		p.during()
	}
	return p.result, nil
}
func TestUnionIDIntegration(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)
	box, _ := secretbox.New(strings.Repeat("ab", 32))
	enc, _ := box.Seal("test-secret")
	snap := openaccount.Snapshot{State: "bound", BindingID: "2", OpenAppID: "wxOpen"}
	p := &unionProbe{enc: enc, scope: openaccount.Scope{TenantID: 17, AppID: "wxA", Ownership: "11"}, before: snap, current: snap}
	profiles := &oaTestStores{row: authorizer.Profile{AppID: "wxA", AccountType: 2, AuthStatus: 1}}
	a := New(Deps{KeyBox: box, Cache: cache.NewLocal(), AccessKeys: p, KeyTokens: p, TokenAudit: tokenaudit.Nop{}, OpenAccounts: p, UnionIDs: p, OAUnionID: p, OA: OAIntegration{Profiles: profiles}})
	r := gin.New()
	a.Register(r.Group("/api/v1"))
	const path = "/api/v1/integration/unionid"
	const body = `{"appid":"wxA", "openid":"oPrivate"}`
	call := func(url, input, secret string, want int, contains string) {
		t.Helper()
		req := httptest.NewRequest("POST", url, strings.NewReader(input))
		if err := accesskey.NewSigner("ak_test", secret).Sign(req, []byte(input)); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ {
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			var res struct{ Code int }
			if json.Unmarshal(w.Body.Bytes(), &res) != nil || res.Code != want || !strings.Contains(w.Body.String(), contains) {
				t.Fatal(w.Body.String(), want, contains)
			}
			if want != 200 {
				if strings.Contains(w.Body.String(), "Private") {
					t.Fatal("identity leaked")
				}
				break
			}
			replay := httptest.NewRequest("POST", url, strings.NewReader(input))
			replay.Header = req.Header.Clone()
			req = replay
			want, contains = 401, ""
		}
	}
	call(exchangePath, `{"appid":"wxA"}`, "test-secret", 200, "issued")
	call(path, body, "test-secret", 403, "")
	p.enabled = true
	for _, bad := range []string{`{"appid":"wxA"}`, `{"AppID":"wxA","openid":"o"}`, `{"appid":"wxA","openid":"o","openid":"o"}`, `{"appid":"wxA","openid":"o","open_appid":"x"}`, body + "{}", `{"appid":"wxA","openid":" o"}`} {
		call(path, bad, "test-secret", 400, "")
	}
	call(path, body, "wrong", 401, "")
	call(path, strings.ReplaceAll(body, "wxA", "wxa"), "test-secret", 403, "")
	query := func(code int, contains string) { t.Helper(); call(path, body, "test-secret", code, contains) }
	p.scope.TenantID = 18
	query(403, "")
	p.scope.TenantID = 17
	p.refreshErr = errors.New("oPrivate")
	query(502, "")
	p.refreshErr = openaccount.ErrPermission
	query(403, "")
	p.refreshErr = nil
	p.before.State = "pending"
	query(409, "")
	p.before = snap
	p.before.BindingID = "1"
	query(409, "")
	p.current = openaccount.Snapshot{State: "unbound", BindingID: "3"}
	p.before = p.current
	query(200, `"open_appid":null`)
	query(200, `"reason":"unbound"`)
	p.before, p.current = snap, snap
	query(200, "login_required")
	p.result = oaclient.UnionIDResult{Status: "found", UnionID: "uPrivate"}
	query(200, `"unionid":"uPrivate"`)
	profiles.row.AccountType = 1
	query(200, `"unionid":"uPrivate"`)
	p.during = func() { p.enabled = false }
	query(403, "")
	p.enabled = true
	p.during = func() { p.scope.Ownership = "12" }
	query(409, "")
	p.scope.Ownership = "11"
	p.during = func() { p.current.BindingID = "3" }
	query(409, "")
	p.current = snap
	p.during = nil
	for status, code := range map[string]int{"forbidden": 403, "changed": 409, "conflict": 409, "unknown": 502} {
		p.result = oaclient.UnionIDResult{Status: status}
		query(code, "")
	}
	p.result.Status = "missing"
	query(200, "authorization_required")
	query(200, `"unionid":null`)
	a.deps.OAUnionID = nil
	query(502, "")
	if strings.Contains(logs.String(), "Private") || strings.Contains(logs.String(), "test-secret") {
		t.Fatal("sensitive logs")
	}
}
