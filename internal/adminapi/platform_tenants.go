package adminapi

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

func (a *API) registerTenantOperations(g *gin.RouterGroup) {
	g.GET("/tenants", a.listTenants)
	g.GET("/tenants/:tid", a.getTenant)
	a.write(g, http.MethodPost, "/tenants", oplog.ActionPlatformTenantCreate, a.createTenant)
	a.write(g, http.MethodPut, "/tenants/:tid/developer-mode", oplog.ActionPlatformTenantDeveloperMode, a.updateDeveloperMode)
	a.write(g, http.MethodPatch, "/tenants/:tid", oplog.ActionPlatformTenantStatus, a.updateTenant)
	g.GET("/accounts", a.listAccounts)
	g.POST("/accounts/:id/phone", a.revealAccountPhone)
	a.write(g, http.MethodPatch, "/accounts/:id", oplog.ActionPlatformAccountUpdate, a.updateAccount)
	g.GET("/platform/sms-providers", a.getSMSProviders)
	a.write(g, http.MethodPut, "/platform/sms-providers", oplog.ActionSMSProvidersUpdate, a.updateSMSProviders)
	g.GET("/platform/settings", a.getSettings)
	a.write(g, http.MethodPut, "/platform/settings", oplog.ActionPlatformSettingsUpdate, a.updateSettings)
	g.GET("/platform/system-settings", a.listSystemSettings)
	a.write(g, http.MethodPatch, "/platform/system-settings/:key", oplog.ActionPlatformSettingsUpdate, a.updateSystemSetting)
	g.GET("/platform/file-storage", a.fileStorage)
	a.write(g, http.MethodPut, "/platform/file-storage", oplog.ActionPlatformSettingsUpdate, a.saveFileStorage)
	g.POST("/platform/file-storage/test", a.testFileStorage)
	g.GET("/platform/public-site", a.getPublicSite)
	a.write(g, http.MethodPut, "/platform/public-site", oplog.ActionPublicSiteUpdate, a.updatePublicSite)
	g.POST("/platform/public-site/upload-token", a.publicSiteUploadToken)
	g.POST("/platform/public-site/upload-confirm", a.publicSiteUploadConfirm)
	const cases = "/platform/public-site/cases"
	g.GET(cases, a.listPublicCases)
	a.write(g, http.MethodPost, cases, oplog.ActionPublicCaseCreate, a.savePublicCase)
	a.write(g, http.MethodPut, cases+"/:id", oplog.ActionPublicCaseEdit, a.savePublicCase)
	a.write(g, http.MethodPut, cases+"/:id/published", oplog.ActionPublicCasePublish, a.publishPublicCase)
	a.write(g, http.MethodPut, cases+"/order", oplog.ActionPublicCaseOrder, a.orderPublicCases)
}

func positiveParam(c *gin.Context, name string) (int64, bool) {
	id, err := strconv.ParseInt(c.Param(name), 10, 64)
	if err != nil || id <= 0 {
		httpx.ErrorL(c, http.StatusBadRequest, "ID 须为正整数")
		return 0, false
	}
	return id, true
}

func listPage(c *gin.Context) (limit, offset int) {
	return clampInt(c.Query("limit"), defaultPageSize, 1, maxPageSize), clampInt(c.Query("offset"), 0, 0, 1<<20)
}

func tenantOperationError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, tenant.ErrNotFound):
		httpx.ErrorS(c, httpx.SubNotFound, "租户不存在")
	case errors.Is(err, account.ErrNotFound):
		httpx.ErrorS(c, httpx.SubNotFound, "账号不存在")
	default:
		httpx.Fail(c, http.StatusInternalServerError, "租户管理操作失败", err)
	}
}

func platformTenantSummary(t *tenant.Tenant, ownerPhone string) gin.H {
	var creator *string
	if t.CreatorAccountID != nil {
		id := strconv.FormatInt(*t.CreatorAccountID, 10)
		creator = &id
	}
	return gin.H{
		"tenant_id":          strconv.FormatInt(t.ID, 10),
		"name":               t.Name,
		"status":             t.Status,
		"owner_account_id":   strconv.FormatInt(t.OwnerAccountID, 10),
		"owner_phone":        account.MaskPhone(ownerPhone),
		"creator_account_id": creator,
		"created_at":         t.CreatedAt,
		"updated_at":         t.UpdatedAt,
	}
}

func (a *API) listTenants(c *gin.Context) {
	limit, offset := listPage(c)
	f := tenant.ListFilter{Search: strings.TrimSpace(c.Query("q")), Limit: limit, Offset: offset}
	if c.Request.URL.Query().Has("status") {
		raw := c.Query("status")
		if raw != "0" && raw != "1" {
			httpx.ErrorL(c, http.StatusBadRequest, "状态必须为 0 或 1")
			return
		}
		status := tenant.StatusActive
		if raw == "0" {
			status = tenant.StatusDisabled
		}
		f.Status = &status
	}
	rows, total, err := a.d.Tenants.List(c.Request.Context(), f)
	if err != nil {
		tenantOperationError(c, err)
		return
	}
	items := make([]gin.H, 0, len(rows))
	for _, r := range rows {
		items = append(items, platformTenantSummary(&r.Tenant, r.OwnerPhone))
	}
	httpx.OK(c, gin.H{"items": items, "total": total, "limit": limit, "offset": offset})
}

func (a *API) createTenant(c *gin.Context) {
	var req struct {
		Name       string `json:"name"`
		OwnerPhone string `json:"owner_phone"`
	}
	if c.ShouldBindJSON(&req) != nil || !account.ValidPhone(req.OwnerPhone) {
		httpx.ErrorL(c, http.StatusBadRequest, "请提供租户名称和有效的 owner 手机号")
		return
	}
	name, err := tenant.NormalizeName(req.Name)
	if err != nil {
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
		return
	}
	ctx := c.Request.Context()
	owner, _, err := a.d.Accounts.GetOrCreateByPhone(ctx, req.OwnerPhone)
	if err != nil {
		tenantOperationError(c, err)
		return
	}
	t, err := a.d.Tenants.Create(ctx, tenant.CreateParams{Name: name, OwnerAccountID: owner.ID})
	if err != nil {
		tenantOperationError(c, err)
		return
	}
	oplog.SetTarget(c, oplog.Target{TenantID: &t.ID})
	oplog.SetDetail(c, map[string]any{"owner_phone": account.MaskPhone(owner.Phone)})
	httpx.Created(c, platformTenantSummary(t, owner.Phone))
}

func (a *API) getTenant(c *gin.Context) {
	id, ok := positiveParam(c, "tid")
	if !ok {
		return
	}
	ctx := c.Request.Context()
	row, err := a.d.Tenants.Get(ctx, id)
	if err != nil {
		tenantOperationError(c, err)
		return
	}
	members, err := a.d.Tenants.ListMembers(ctx, id)
	if err != nil {
		tenantOperationError(c, err)
		return
	}
	items := make([]gin.H, 0, len(members))
	var ownerPhone string
	for _, m := range members {
		if m.AccountID == row.OwnerAccountID {
			ownerPhone = m.Phone
		}
		items = append(items, gin.H{"account_id": strconv.FormatInt(m.AccountID, 10), "phone": account.MaskPhone(m.Phone), "role": m.Role.String(), "created_at": m.CreatedAt})
	}
	profiles, err := a.d.Profiles.ListProfilesForTenant(ctx, id, nil)
	if err != nil {
		tenantOperationError(c, err)
		return
	}
	permissions := make(map[string][]tenantperm.Key, 2)
	for _, role := range []tenantperm.Role{tenantperm.RoleAdmin, tenantperm.RoleUser} {
		keys, err := a.d.Tenants.RolePermissions(ctx, id, role)
		if err != nil {
			tenantOperationError(c, err)
			return
		}
		if keys == nil {
			keys = []tenantperm.Key{}
		}
		permissions[role.String()] = keys
	}
	data := platformTenantSummary(row, ownerPhone)
	data["developer_mode"] = row.DeveloperMode
	data["members"] = items
	data["authorizers"] = profiles
	data["role_permissions"] = permissions
	httpx.OK(c, data)
}

func (a *API) updateDeveloperMode(c *gin.Context) {
	id, ok := positiveParam(c, "tid")
	if !ok {
		return
	}
	oplog.SetTarget(c, oplog.Target{TenantID: &id})
	var body struct {
		DeveloperMode *bool `json:"developer_mode"`
	}
	if c.ShouldBindJSON(&body) != nil || body.DeveloperMode == nil {
		httpx.ErrorL(c, http.StatusBadRequest, "请指定开发者模式")
		return
	}
	oplog.SetDetail(c, map[string]any{"developer_mode": *body.DeveloperMode})
	if err := a.d.Tenants.SetDeveloperMode(c.Request.Context(), id, *body.DeveloperMode); err != nil {
		tenantOperationError(c, err)
		return
	}
	httpx.NoData(c)
}

func (a *API) updateTenant(c *gin.Context) {
	id, ok := positiveParam(c, "tid")
	if !ok {
		return
	}
	if a.d.Oplog != nil {
		row, err := a.d.Tenants.Get(c.Request.Context(), id)
		if err == nil {
			oplog.SetTarget(c, oplog.Target{TenantID: &row.ID})
		} else if !errors.Is(err, tenant.ErrNotFound) {
			a.d.Logger.ErrorContext(c.Request.Context(), "读取租户状态操作的审计归属失败", "tenant_id", id, "err", err)
		}
	}
	var body struct {
		Status *tenant.Status `json:"status"`
	}
	if c.ShouldBindJSON(&body) != nil || body.Status == nil || (*body.Status != tenant.StatusActive && *body.Status != tenant.StatusDisabled) {
		httpx.ErrorL(c, http.StatusBadRequest, "状态必须为 0 或 1")
		return
	}
	if err := a.d.Tenants.SetStatus(c.Request.Context(), id, *body.Status); err != nil {
		tenantOperationError(c, err)
		return
	}
	oplog.SetTarget(c, oplog.Target{TenantID: &id})
	oplog.SetDetail(c, map[string]any{"status": *body.Status})
	httpx.NoData(c)
}
