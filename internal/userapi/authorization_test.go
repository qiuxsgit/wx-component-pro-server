package userapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
	"github.com/gin-gonic/gin"
)

type claimBusiness struct {
	pre, exchanges, claims int
	claimErr               error
	afterExchange          func()
}

func (s *claimBusiness) PreAuthCode(context.Context) (string, error) { s.pre++; return "fakepre", nil }
func (s *claimBusiness) ComponentAppID() string                      { return "comp" }
func (s *claimBusiness) Exchange(context.Context, string) (string, error) {
	s.exchanges++
	if s.afterExchange != nil {
		s.afterExchange()
	}
	return "appid", nil
}
func (s *claimBusiness) ClaimOwnership(ctx context.Context, _ string, tid *int64) (authorizer.OwnershipChange, error) {
	s.claims++
	if s.afterExchange != nil {
		if err := ctx.Err(); err != nil {
			return authorizer.OwnershipChange{}, err
		}
		if _, ok := ctx.Deadline(); !ok {
			return authorizer.OwnershipChange{}, errors.New("ownership write has no deadline")
		}
	}
	return authorizer.OwnershipChange{Current: tid}, s.claimErr
}
func (s *claimBusiness) UnbindOwnership(_ context.Context, _ string, tid int64) (authorizer.OwnershipChange, error) {
	return authorizer.OwnershipChange{Previous: &tid}, nil
}

func TestTenantAuthorizeClaim(t *testing.T) {
	f := newFixture(t)
	f.router = gin.New()
	scopes := &scopeData{role: tenantperm.RoleOwner, status: tenant.StatusActive, owner: 1}
	biz := &claimBusiness{}
	a := New(Deps{Accounts: f.accounts, SMS: f.codes, Cache: f.cache, Sessions: usersession.NewStore(f.cache), Management: scopes, Ownership: scopes,
		Claims: biz, AuthFlow: biz, RedirectHosts: []string{"portal.example"}, Oplog: f.logs})
	f.router.Use(func(c *gin.Context) {
		if strings.HasSuffix(c.Request.URL.Path, "/authorizers/claim") {
			ctx, cancel := context.WithCancel(c.Request.Context())
			defer cancel()
			c.Request = c.Request.WithContext(ctx)
			biz.afterExchange = cancel
		}
		c.Next()
	})
	a.Register(f.router.Group("/api/v1"))
	sid := f.loginSMS(t)
	const path = "/tenants/1/auth-url?redirect_uri="
	good := url.QueryEscape("https://portal.example/r?keep=1")
	for _, q := range []string{url.QueryEscape("https://portal.example.evil"), good + "&kind=unknown", good + "&auth_type=0", good + "&kind=%zz"} {
		res, _ := f.request(t, "GET", path+q, "", sid)
		if res.Code != 400 || biz.pre != 0 {
			t.Fatalf("invalid request: %+v upstream %d", res, biz.pre)
		}
	}
	for _, conflict := range []bool{false, true} {
		res, _ := f.request(t, "GET", path+good+"&kind=mobile&auth_type=2", "", sid)
		var link struct {
			URL, Kind string
			AuthType  int `json:"auth_type"`
		}
		if err := json.Unmarshal(res.Data, &link); err != nil || link.Kind != "mobile" || link.AuthType != 2 {
			t.Fatal(res, err)
		}
		u, err := url.Parse(link.URL)
		if err != nil {
			t.Fatal(err)
		}
		redirect, err := url.Parse(u.Query().Get("redirect_uri"))
		if err != nil {
			t.Fatal(err)
		}
		state := redirect.Query().Get("state")
		if state == "" || redirect.Query().Get("keep") != "1" {
			t.Fatal("bad redirect")
		}
		body := fmt.Sprintf(`{"state":%q,"auth_code":"fakecode-%t"}`, state, conflict)
		if conflict {
			biz.claimErr = authorizer.ErrOwnedByOther
		}
		res, _ = f.request(t, "POST", "/tenants/1/authorizers/claim", body, sid)
		if conflict && res.SubCode != 40907 || !conflict && res.Code != 200 {
			t.Fatal(res)
		}
		last := f.logs.rows[len(f.logs.rows)-1]
		if last.Target.AppID != "appid" || *last.Target.TenantID != 1 || last.Detail != nil {
			t.Fatal(last)
		}
		res, _ = f.request(t, "POST", "/tenants/1/authorizers/claim", body, sid)
		if res.SubCode != 40003 {
			t.Fatal(res)
		}
	}
	if biz.pre != 2 || biz.exchanges != 2 || biz.claims != 2 {
		t.Fatal(biz)
	}
}
