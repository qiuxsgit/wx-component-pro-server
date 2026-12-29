package userapi

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/analytics"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
)

type analyticsProbe struct {
	scopeData
	analytics.Store
	perms      []tenantperm.Key
	kinds      []string
	dispatched *int
}

func (p *analyticsProbe) RolePermissions(context.Context, int64, tenantperm.Role) ([]tenantperm.Key, error) {
	if p.granted {
		return []tenantperm.Key{tenantperm.MPAdRevenueView}, nil
	}
	return p.perms, nil
}
func (p *analyticsProbe) Accounts(_ context.Context, f analytics.Filter) ([]analytics.Account, error) {
	if f.TenantID != 1 || (p.role == tenantperm.RoleUser && !f.Assigned) || f.UserID == 0 || f.AppID != "" && f.AppID != "wx" {
		return nil, tenant.ErrForbidden
	}
	return []analytics.Account{{AppID: "wx", Type: 2, FuncIDs: []int{135, 18}}}, nil
}
func (p *analyticsProbe) Read(_ context.Context, _ []analytics.Account, kinds []string, _, _ string) error {
	if p.dispatched != nil {
		*p.dispatched++
	}
	p.kinds = kinds
	return nil
}
func TestAnalyticsProgressArrivesBeforeCompletion(t *testing.T) {
	events := make(chan analytics.Progress, 1)
	events <- analytics.Progress{Type: "progress", Name: "账号一", Kind: "sources", Total: 2}
	g := gin.New()
	g.POST("/sync", func(c *gin.Context) { streamAnalytics(c, nil, analytics.Result{Events: events}) })
	server := httptest.NewServer(g)
	defer server.Close()
	client := server.Client()
	client.Timeout = 3 * time.Second
	res, err := client.Post(server.URL+"/sync", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close() //nolint:errcheck // 测试只读响应
	scanner := bufio.NewScanner(res.Body)
	next := func() analytics.Progress {
		t.Helper()
		for scanner.Scan() {
			if line, ok := strings.CutPrefix(scanner.Text(), "data: "); ok {
				var e analytics.Progress
				if err := json.Unmarshal([]byte(line), &e); err != nil {
					t.Fatal(err)
				}
				return e
			}
		}
		t.Fatalf("missing SSE frame: %v", scanner.Err())
		return analytics.Progress{}
	}
	if e := next(); e.Type != "progress" || e.Kind != "sources" || e.Name != "账号一" {
		t.Fatal(e)
	}
	events <- analytics.Progress{Type: "done", Completed: 2, Total: 2}
	if e := next(); e.Type != "done" || e.Completed != 2 {
		t.Fatal(e)
	}
}

func TestAnalyticsSyncStream(t *testing.T) {
	f := newFixture(t)
	f.router = gin.New()
	p := &analyticsProbe{scopeData: scopeData{role: tenantperm.RoleOwner, status: tenant.StatusActive, owner: 1, assigned: true}}
	svc := &analytics.Service{Store: p, Cache: f.cache}
	New(Deps{Accounts: f.accounts, SMS: f.codes, Cache: f.cache, Sessions: usersession.NewStore(f.cache), Management: p, Ownership: p, Analytics: svc}).Register(f.router.Group("/api/v1"))
	cookie := f.loginSMS(t)
	request := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/tenants/1/analytics/sync?kind=oa", strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("X-Workspace-Request", "1")
		req.AddCookie(cookie)
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, req)
		return w
	}
	w := request()
	if !w.Flushed || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/event-stream") || w.Header().Get("X-Accel-Buffering") != "no" || !strings.Contains(w.Body.String(), `data: {"type":"done"`) {
		t.Fatalf("empty stream: %s", w.Body)
	}
	p.role = tenantperm.RoleUser
	if w = request(); !strings.Contains(w.Body.String(), `"code":403`) || w.Flushed {
		t.Fatalf("unexpected non-owner stream %s", w.Body)
	}
}

func TestAnalyticsGrants(t *testing.T) {
	f := newFixture(t)
	f.router = gin.New()
	p := &analyticsProbe{scopeData: scopeData{role: tenantperm.RoleUser, status: tenant.StatusActive, owner: 1, assigned: true}}
	New(Deps{Accounts: f.accounts, SMS: f.codes, Cache: f.cache, Sessions: usersession.NewStore(f.cache), Management: p, Ownership: p, Analytics: &analytics.Service{Store: p, Cache: f.cache}}).Register(f.router.Group("/api/v1"))
	cookie := f.loginSMS(t)
	check := func(path string, want int) {
		t.Helper()
		res, _ := f.request(t, "GET", "/tenants/1/analytics/"+path, "", cookie)
		if res.Code != want {
			t.Errorf("%s got %+v want %d", path, res, want)
		}
	}
	check("ads/settlements", 403)
	check("publisher/metrics/income", 403)
	check("publisher/inventory", 403)
	p.perms = []tenantperm.Key{tenantperm.MPAdRevenueView}
	check("ads/metrics/income", 200)
	check("publisher/metrics/income", 200)
	if len(p.kinds) != 1 || p.kinds[0] != "publisher_ads" {
		t.Fatal(p.kinds)
	}
	check("publisher/units", 200)
	check("publisher/inventory", 200)
	check("publisher/daily", 200)
	check("publisher/efficiency?appid=wx", 403)
	check("publisher/settlements", 200)
	check("publisher/insights/traffic_income/evidence?appid=wx", 403)
	check("ads/settlements", 200)
	check("ads/insights", 200)
	if len(p.kinds) != 1 || p.kinds[0] != "ads" {
		t.Fatal(p.kinds)
	}
	check("ads/insights/traffic_income/evidence?appid=wx", 403)
	check("ads/efficiency?appid=wx", 403)
	check("metrics/mp_visit_pv", 403)
	check("ads/accounts/wx?appid=other", 400)
	check("ads/settlements?project_id=1", 403)
	check("ads/settlements?appid=other", 403)
	p.perms = []tenantperm.Key{tenantperm.MPAnalyticsView}
	check("metrics/mp_visit_pv", 200)
	check("ads/metrics/income", 403)
	check("metrics/mp_visit_pv?days=11", 400)
	p.perms = append(p.perms, tenantperm.MPAdRevenueView)
	check("ads/efficiency?appid=wx", 200)
}
