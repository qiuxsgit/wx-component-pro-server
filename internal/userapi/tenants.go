package userapi

import (
	"strconv"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

type tenantItem struct {
	ID         string        `json:"tenant_id"`
	Name       string        `json:"name"`
	Status     tenant.Status `json:"status"`
	Role       string        `json:"role"`
	Identifier string        `json:"identifier"`
	Remark     string        `json:"remark"`
}

func tenantResponse(t tenant.Tenant, role tenantperm.Role) tenantItem {
	return tenantItem{ID: strconv.FormatInt(t.ID, 10), Name: t.Name, Status: t.Status, Role: role.String(), Identifier: t.Identifier, Remark: t.Remark}
}

func (a *API) listTenants(c *gin.Context) {
	memberships, err := a.deps.Tenants.ListMemberships(c.Request.Context(), currentUser(c).ID)
	if err != nil {
		fail(c, err)
		return
	}
	out := make([]tenantItem, 0, len(memberships))
	for _, membership := range memberships {
		out = append(out, tenantResponse(membership.Tenant, membership.Role))
	}
	httpx.OK(c, out)
}

func (a *API) createTenant(c *gin.Context) {
	var req struct {
		Name       string `json:"name" binding:"required"`
		Identifier string `json:"identifier"`
		Remark     string `json:"remark"`
	}
	if !bind(c, &req) {
		return
	}
	name, err := tenant.NormalizeName(req.Name)
	if err != nil {
		fail(c, err)
		return
	}
	ctx, user := c.Request.Context(), currentUser(c)
	quota := user.TenantQuota
	if quota == nil {
		defaultQuota, err := a.deps.Settings.TenantQuotaDefault(ctx)
		if err != nil {
			fail(c, err)
			return
		}
		quota = &defaultQuota
	}
	t, err := a.deps.Tenants.Create(ctx, tenant.CreateParams{
		Name: name, Identifier: req.Identifier, Remark: req.Remark, OwnerAccountID: user.ID, SelfServiceQuota: quota,
	})
	if err != nil {
		fail(c, err)
		return
	}
	oplog.SetTarget(c, oplog.Target{TenantID: &t.ID})
	httpx.Created(c, tenantResponse(*t, tenantperm.RoleOwner))
}
