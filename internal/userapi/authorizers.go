package userapi

import (
	"context"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
)

type TenantProfileStore interface {
	ListProfilesForTenant(context.Context, int64, *int64) ([]authorizer.TenantSummary, error)
}

func (a *API) registerAuthorizers(g *gin.RouterGroup) {
	a.registerFiling(g)
	const list = "/tenants/:tid/authorizers"
	a.reg(g, "GET", "/tenants/:tid/auth-url", tenantperm.AuthorizerAuthorize, "", a.authURL)
	a.reg(g, "POST", list+"/claim", tenantperm.AuthorizerAuthorize, "", a.claimAuthorizer)
	a.reg(g, "POST", list+"/:appid/profile/refresh", tenantperm.AuthorizerAuthorize, "authorizer.profile.refresh", a.syncAuthorizerProfile)
	a.reg(g, "DELETE", list+"/:appid/ownership", tenantperm.AuthorizerUnbind, "", a.unbindAuthorizer)
	a.reg(g, "POST", list+"/:appid/users/list", tenantperm.MPUsersView, "", a.listMPUsers)
	a.reg(g, "GET", list, PermMember, "", a.listAuthorizers)
	canRelease := func(c *gin.Context) bool {
		if err := a.authorize(c, tenantperm.MPRelease, true); err != nil {
			fail(c, err)
			return false
		}
		return true
	}
	h := a.deps.Authorizers.WithWriteChecks(func(c *gin.Context) bool {
		if err := a.checkOwnership(c.Request.Context(), c.Param("appid"), tenantID(c)); err != nil {
			fail(c, err)
			return false
		}
		return true
	}, canRelease).WithSubscribeChecks(func(c *gin.Context) int64 { return currentUser(c).ID }, func(c *gin.Context, perm tenantperm.Key) error {
		return a.authorize(c, perm, true)
	}).WithScreenshotCheck(a.screenshotVisible)
	a.reg(g, "GET", "/tenants/:tid/templates", PermMember, "", func(c *gin.Context) {
		h.Templates(c, tenantID(c), a.deps.TemplatePolicies, currentMembership(c).Tenant.DeveloperMode)
	})
	a.reg(g, "POST", list+"/:appid/commit", tenantperm.MPCodeCommit, "", h.CommitIfVisible(a.templateVisible))
	developerMode := func(c *gin.Context) bool {
		if !currentMembership(c).Tenant.DeveloperMode {
			fail(c, tenant.ErrForbidden)
			return false
		}
		return true
	}
	a.reg(g, "GET", list+"/:appid/template-drafts", tenantperm.MPCodeCommit, "", func(c *gin.Context) {
		if developerMode(c) {
			h.TemplateDrafts(c, tenantID(c))
		}
	})
	a.reg(g, "POST", list+"/:appid/import-and-commit", tenantperm.MPCodeCommit, "mp.import_and_commit", func(c *gin.Context) {
		if !developerMode(c) {
			return
		}
		h.ImportAndCommit(c, tenantID(c), nil, func(c *gin.Context) bool {
			if err := a.authorize(c, tenantperm.MPCodeCommit, true); err != nil {
				fail(c, err)
				return false
			}
			return developerMode(c)
		})
	})
	for _, r := range h.Routes(PermMember, tenantID) {
		a.reg(g, r.Method, list+"/:appid"+r.Path, r.Permission, r.AuditAction(), r.Handler)
	}
}

func (a *API) screenshotVisible(c *gin.Context) bool {
	id, err := c.Cookie(usersession.CookieName)
	if err != nil {
		return false
	}
	row, err := a.resolveUser(c.Request.Context(), id)
	return err == nil && row.ID == currentUser(c).ID && a.authorize(c, PermMember, true) == nil
}

func (a *API) listAuthorizers(c *gin.Context) {
	m := currentMembership(c)
	var uid *int64
	if m.Role == tenantperm.RoleUser {
		uid = &currentUser(c).ID
	}
	profiles, err := a.deps.Profiles.ListProfilesForTenant(c.Request.Context(), m.Tenant.ID, uid)
	if err != nil {
		fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"items": profiles})
}

func (a *API) templateVisible(c *gin.Context, id int64) bool {
	policies, err := a.deps.TemplatePolicies.Policies(c.Request.Context(), []int64{id})
	if err != nil {
		fail(c, err)
		return false
	}
	if !policies[id].VisibleTo(tenantID(c)) {
		httpx.ErrorS(c, httpx.SubNotFound, "模板不存在")
		return false
	}
	return true
}
