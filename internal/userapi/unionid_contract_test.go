package userapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/accesskey"
	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaclient"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/openaccount"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"github.com/gin-gonic/gin"
)

type contractProbe struct {
	unionProbe
	client *oaclient.Client
}

func (p *contractProbe) CheckUnionIDKey(_ context.Context, key, app string) (int64, int64, string, error) {
	if !p.enabled || key != "ak_test" || app != p.scope.AppID {
		return 0, 0, "", tenant.ErrForbidden
	}
	return 5, 7, p.enc, nil
}

func (p *contractProbe) LookupMP(_ context.Context, sc openaccount.Scope, b openaccount.Snapshot, id string) (string, error) {
	if sc != p.scope || b != p.current || id != "o1" {
		return "", openaccount.ErrChanged
	}
	if b.BindingID == "502" && b.OpenAppID == "wxA" {
		return "u1", nil
	}
	return "", nil
}

func (p *contractProbe) UnionID(ctx context.Context, in oaclient.UnionIDRequest) (oaclient.UnionIDResult, error) {
	out, err := p.client.UnionID(ctx, in)
	if p.during != nil {
		p.during()
	}
	return out, err
}

func TestUnionIDContract(t *testing.T) {
	const body = `{"tenant_id":"7","appid":"wxOA","ownership_binding":"101","binding_id":"502","open_appid":"wxA","openid":"o2"}`
	const found = `{"status":"found","unionid":"u1"}`
	secret := strings.Repeat("b", 32)
	replies := make(chan string, 3)
	replies <- found
	replies <- `{"status":"missing"}`
	replies <- found
	close(replies)
	oa := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		sig, parseErr := accesskey.Parse(r.Header, time.Now())
		if err != nil || parseErr != nil || !sig.Verify(r, raw, secret) || r.Method != "POST" || r.RequestURI != "/internal/oa/unionid" || string(raw) != body {
			t.Error("invalid signed OA request")
		}
		_, _ = io.WriteString(w, <-replies)
	}))
	defer oa.Close()
	client, err := oaclient.New(oa.URL, "ak_test", secret)
	if err != nil {
		t.Fatal(err)
	}
	box, _ := secretbox.New(strings.Repeat("ab", 32))
	enc, _ := box.Seal("workspace-secret")
	p := &contractProbe{client: client}
	p.enabled, p.enc = true, enc
	p.current = openaccount.Snapshot{State: "bound", BindingID: "502", OpenAppID: "wxA"}
	profiles := &oaTestStores{}
	r := gin.New()
	New(Deps{KeyBox: box, Cache: cache.NewLocal(), AccessKeys: p, KeyTokens: p, OpenAccounts: p, UnionIDs: p, OAUnionID: p, OA: OAIntegration{Profiles: profiles}}).Register(r.Group("/api/v1"))
	query := func(app string, want int, data string) {
		t.Helper()
		profiles.row = authorizer.Profile{AppID: app, AuthStatus: 1, AccountType: 1}
		id := "o2"
		if app == "wxMP" {
			id = "o1"
			profiles.row.AccountType = 2
		}
		p.scope = openaccount.Scope{TenantID: 7, AppID: app, Ownership: "101"}
		p.before = p.current
		input := `{"appid":"` + app + `","openid":"` + id + `"}`
		req := httptest.NewRequest("POST", "/api/v1/integration/unionid", strings.NewReader(input))
		if err := accesskey.NewSigner("ak_test", "workspace-secret").Sign(req, []byte(input)); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var got struct {
			Code    int
			Message string
			Data    map[string]any
		}
		var expected map[string]any
		if data != "" && json.Unmarshal([]byte(data), &expected) != nil {
			t.Fatal("invalid expected data")
		}
		if json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Code != want || !reflect.DeepEqual(got.Data, expected) {
			t.Fatal(w.Body.String())
		}
		if want != 200 {
			for _, secret := range []string{app, id, "wxA", "u1"} {
				if strings.Contains(got.Message, secret) || strings.Contains(w.Body.String(), `"`+secret+`"`) {
					t.Fatal("identity leaked")
				}
			}
		}
	}
	query("wxOA", 200, `{"appid":"wxOA","openid":"o2","open_appid":"wxA","unionid":"u1"}`)
	query("wxMP", 200, `{"appid":"wxMP","openid":"o1","open_appid":"wxA","unionid":"u1"}`)

	query("wxOA", 200, `{"appid":"wxOA","openid":"o2","open_appid":"wxA","reason":"authorization_required","unionid":null}`)

	p.during = func() { p.enabled = false }
	query("wxOA", 403, "")
	p.during, p.enabled = nil, true
	p.current = openaccount.Snapshot{State: "unbound", BindingID: "504"}
	query("wxMP", 200, `{"appid":"wxMP","openid":"o1","open_appid":null,"reason":"unbound","unionid":null}`)
	p.current = openaccount.Snapshot{State: "bound", BindingID: "503", OpenAppID: "wxA"}
	query("wxMP", 200, `{"appid":"wxMP","openid":"o1","open_appid":"wxA","reason":"login_required","unionid":null}`)
	p.current.BindingID = ""
	query("wxMP", 409, "")
}
