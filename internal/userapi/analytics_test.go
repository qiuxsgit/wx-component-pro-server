package userapi

import (
	"context"
	"testing"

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
