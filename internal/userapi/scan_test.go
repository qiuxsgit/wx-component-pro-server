package userapi

import (
	"context"
	"encoding/json"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
	"github.com/gin-gonic/gin"
)

func (s *claimBusiness) PreAuthCodeExpiry(context.Context) (string, int, error) {
	return "fakepre", 120, nil
}

func TestScanWithoutMobileSession(t *testing.T) {
	for _, test := range []struct {
		name, status string
		claims       int
	}{
		{"success", "succeeded", 1}, {"revoked", "failed", 0}, {"conflict", "failed", 1}, {"expired", "expired", 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t)
			f.router = gin.New()
			scopes := &scopeData{role: tenantperm.RoleOwner, status: tenant.StatusActive, owner: 1}
			biz := &claimBusiness{}
			New(Deps{Accounts: f.accounts, SMS: f.codes, Cache: f.cache, Sessions: usersession.NewStore(f.cache), Management: scopes, Claims: biz, AuthFlow: biz, RedirectHosts: []string{"portal.example"}, Oplog: f.logs}).Register(f.router.Group("/api/v1"))
			sid := f.loginSMS(t)
			const path = "/tenants/1/authorizers/scan-attempts"
			res, _ := f.request(t, "POST", path, `{"auth_type":2}`, sid)
			var start struct {
				ID  string `json:"attempt_id"`
				URL string
			}
			if err := json.Unmarshal(res.Data, &start); err != nil || start.ID == "" {
				t.Fatal(res, err)
			}
			link, _ := url.Parse(start.URL)
			redirect, _ := url.Parse(link.Query().Get("redirect_uri"))
			if redirect.Host != "portal.example" || redirect.Query().Get("state") == "" || redirect.Query().Get("state") == start.ID {
				t.Fatal("invalid callback")
			}
			original, _, err := f.cache.Get(t.Context(), attemptPrefix+start.ID)
			if err != nil {
				t.Fatal(err)
			}
			var row scanAttempt
			if err = json.Unmarshal([]byte(original), &row); err != nil {
				t.Fatal(err)
			}
			if until := time.Until(row.Expires); until <= 110*time.Second || until > 120*time.Second {
				t.Fatal(until)
			}
			for _, field := range []string{"tenant", "actor"} {
				other := row
				if field == "tenant" {
					other.Tenant++
				} else {
					other.Actor++
				}
				raw, _ := json.Marshal(other)
				if err = f.cache.Set(t.Context(), attemptPrefix+start.ID, string(raw), time.Minute); err != nil {
					t.Fatal(err)
				}
				denied, _ := f.request(t, "GET", path+"/"+start.ID, "", sid)
				if denied.Code != 404 {
					t.Fatal(denied)
				}
			}
			if test.name == "expired" {
				row.Expires = time.Now().Add(-time.Minute)
			}
			raw, _ := json.Marshal(row)
			if err = f.cache.Set(t.Context(), attemptPrefix+start.ID, string(raw), time.Minute); err != nil {
				t.Fatal(err)
			}
			if test.name == "revoked" {
				scopes.role = tenantperm.RoleAdmin
			}
			if test.name == "conflict" {
				biz.claimErr = authorizer.ErrOwnedByOther
			}

			if test.name == "success" {
				biz.afterExchange = func() {
					pending := httptest.NewRecorder()
					f.router.ServeHTTP(pending, httptest.NewRequest("GET", redirect.RequestURI()+"&auth_code=fake", nil))
					if pending.Code != 303 || pending.Header().Get("Location") != "/api/v1"+callbackPath+"?result=pending" {
						t.Fatalf("duplicate callback during exchange: %d %s", pending.Code, pending.Header().Get("Location"))
					}
				}
			}
			for range 2 {
				w := httptest.NewRecorder()
				f.router.ServeHTTP(w, httptest.NewRequest("GET", redirect.RequestURI()+"&auth_code=fake", nil))
				if w.Code != 303 || w.Header().Get("Location") != "/api/v1"+callbackPath+"?result="+test.status {
					t.Fatal(w.Code)
				}
			}
			scopes.role = tenantperm.RoleOwner
			res, _ = f.request(t, "GET", path+"/"+start.ID, "", sid)
			if biz.claims != test.claims || biz.exchanges != test.claims || !strings.Contains(string(res.Data), `"status":"`+test.status+`"`) {
				t.Fatal(biz, res)
			}
		})
	}
}
