package userapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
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
			New(Deps{Accounts: f.accounts, SMS: f.codes, Cache: f.cache, Sessions: usersession.NewStore(f.cache), Management: scopes, Claims: biz, AuthFlow: biz, RedirectHosts: func(context.Context) ([]string, error) { return []string{"portal.example"}, nil }, Oplog: f.logs}).Register(f.router.Group("/api/v1"))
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
				location := w.Header().Get("Location")
				if w.Code != http.StatusSeeOther || location != "/api/v1"+callbackPath+"?result="+test.status {
					t.Fatalf("redirect = %d %q", w.Code, location)
				}
				if w.Header().Get("Referrer-Policy") != "no-referrer" || w.Header().Get("Cache-Control") != "no-store" {
					t.Fatalf("redirect headers = %v", w.Header())
				}
				page := httptest.NewRecorder()
				f.router.ServeHTTP(page, httptest.NewRequest(http.MethodGet, location, nil))
				if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `data-result="`+test.status+`"`) {
					t.Fatalf("mobile page = %d, missing %q result", page.Code, test.status)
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

func TestScanPhoneResult(t *testing.T) {
	router := gin.New()
	New(Deps{}).Register(router.Group("/api/v1"))
	for _, test := range []struct {
		query, status, title, next string
	}{
		{"succeeded", "succeeded", "授权成功", "回到电脑继续"},
		{"pending", "pending", "授权处理中", "回到电脑查看结果"},
		{"failed", "failed", "授权未完成", "回到电脑查看详情"},
		{"expired", "expired", "二维码已过期", "回到电脑重新获取"},
		{"", "expired", "二维码已过期", "回到电脑重新获取"},
		{"<script>unknown</script>", "expired", "二维码已过期", "回到电脑重新获取"},
	} {
		t.Run(test.query, func(t *testing.T) {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1"+callbackPath+"?result="+url.QueryEscape(test.query), nil))
			if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
				t.Fatalf("response = %d %q, want HTML 200", w.Code, w.Header().Get("Content-Type"))
			}
			if w.Header().Get("Referrer-Policy") != "no-referrer" || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("result page headers = %v", w.Header())
			}
			body := w.Body.String()
			for _, want := range []string{`data-result="` + test.status + `"`, "<title>" + test.title + " · 微信工作台</title>", "<h1>" + test.title + "</h1>", test.next} {
				if !strings.Contains(body, want) {
					t.Errorf("result page missing %q", want)
				}
			}
			if strings.Contains(body, "unknown</script>") {
				t.Error("result page echoed the unknown result query")
			}
		})
	}
}
