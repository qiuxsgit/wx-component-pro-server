package userapi

import (
	"errors"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/analytics"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

func (a *API) registerAnalytics(g *gin.RouterGroup) {
	const base = "/tenants/:tid/analytics/"
	for _, route := range []string{
		"metrics/:metric", "trend", "insights", "insights/:rule/evidence", "accounts", "sync/status", "sync/accounts",
		"sources/distribution", "sources/comparison", "sources/:source/trend", "sources/:source/accounts",
		"engagement", "retention", "pages", "portrait", "articles", "follow-sources", "publisher/inventory", "publisher/daily",
		"ads/metrics/:metric", "ads/trend", "ads/insights", "ads/insights/:rule/evidence", "ads/contributions",
		"ads/accounts/:appid", "ads/efficiency", "ads/units", "ads/settlement-totals/:metric", "ads/settlements", "ads/settlements/:id",
	} {
		a.reg(g, "GET", base+route, PermCustom, "", func(c *gin.Context) { a.workspaceAnalytics(c, route) })
		if suffix, ok := strings.CutPrefix(route, "ads/"); ok {
			path := "publisher/" + suffix
			a.reg(g, "GET", base+path, PermCustom, "", func(c *gin.Context) { a.workspaceAnalytics(c, path) })
		}
	}
	a.reg(g, "POST", base+"sync", PermOwner, "analytics.sync", func(c *gin.Context) {
		if c.GetHeader("X-Workspace-Request") != "1" || c.ContentType() != "application/json" {
			httpx.ErrorL(c, 400, "请在工作台内操作")
			return
		}
		a.workspaceAnalytics(c, "sync")
	})
}
func (a *API) workspaceAnalytics(c *gin.Context, route string) {
	if a.deps.Analytics == nil {
		httpx.ErrorL(c, 503, "数据分析暂不可用")
		return
	}
	var q struct {
		ProjectID int64 `form:"project_id" binding:"min=0"`
		Days      int   `form:"days,default=14" binding:"oneof=7 14 30"`
		Page      int   `form:"page,default=1" binding:"min=1,max=1000000"`
		Limit     int   `form:"limit,default=20" binding:"min=1,max=100"`
	}
	if err := c.ShouldBindQuery(&q); err != nil || c.Query("project_id") != "" && q.ProjectID == 0 {
		httpx.ErrorL(c, 400, analytics.ErrInput.Error())
		return
	}
	role := currentMembership(c).Role
	f := analytics.Filter{TenantID: tenantID(c), UserID: currentUser(c).ID, Owner: role == tenantperm.RoleOwner, Assigned: role == tenantperm.RoleUser,
		ProjectID: q.ProjectID, AppID: c.Query("appid"), Kind: c.Query("kind"), End: c.Query("end"), Days: q.Days, Page: q.Page, Limit: q.Limit,
		Metric: c.Query("metric"), Scope: c.Query("scope"), Rule: c.Param("rule"), Source: c.Query("source"), Group: c.Query("group"), Slot: c.Query("slot"), ID: c.Param("id")}
	if app := c.Param("appid"); app != "" {
		if f.AppID != "" && app != f.AppID {
			httpx.ErrorL(c, 400, analytics.ErrInput.Error())
			return
		}
		f.AppID = app
	}
	if m := c.Param("metric"); m != "" {
		f.Metric = m
		route = strings.Replace(route, ":metric", m, 1)
	}
	if source := c.Param("source"); source != "" {
		f.Source = source
		route = strings.Replace(route, ":source/", "", 1)
	}
	ctx := c.Request.Context()
	var keys []tenantperm.Key
	if !f.Owner {
		var err error
		keys, err = a.deps.Management.RolePermissions(ctx, f.TenantID, role)
		if err != nil {
			fail(c, err)
			return
		}
	}
	can := func(k tenantperm.Key) bool { return f.Owner || slices.Contains(keys, k) }
	if f.ProjectID != 0 && !can(tenantperm.ProjectRead) {
		fail(c, tenant.ErrForbidden)
		return
	}
	f.Access = analytics.Access{MP: can(tenantperm.MPAnalyticsView), OA: can(tenantperm.OfficialAnalyticsView), Ads: can(tenantperm.MPAdRevenueView)}
	result, err := a.deps.Analytics.Query(ctx, f, route)
	if errors.Is(err, analytics.ErrInput) {
		httpx.ErrorL(c, 400, err.Error())
		return
	}
	if err != nil {
		fail(c, err)
		return
	}
	httpx.OK(c, result)
}
