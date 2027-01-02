package userapi

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/projectmcp"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"github.com/gin-gonic/gin"
)

func (a *API) canGrantKeyTools(c *gin.Context) (bool, error) {
	role := currentMembership(c).Role
	if role == tenantperm.RoleUser {
		return false, nil
	}
	ctx := c.Request.Context()
	allowed, err := a.deps.Management.HasPermission(ctx, tenantID(c), role, tenantperm.AccessKeyManage)
	if err != nil || !allowed {
		return false, err
	}
	return a.deps.AccessKeys.KeyPoliciesEnabled(ctx)
}

func (a *API) canGrantDrafts(c *gin.Context) (bool, error) {
	membership := currentMembership(c)
	if !membership.Tenant.DeveloperMode {
		return false, nil
	}
	return a.deps.Management.HasPermission(c.Request.Context(), tenantID(c), membership.Role, tenantperm.MPCodeCommit)
}

func (a *API) registerProjectTokens(g *gin.RouterGroup) {
	const base = "/tenants/:tid/mcp-tokens"
	const confirm = "/tenants/:tid/mcp-confirmations/:ticket"
	a.reg(g, "GET", confirm, PermMember, "", a.mcpConfirmation)
	a.reg(g, "POST", confirm, PermMember, "mcp.confirm", a.mcpConfirmation)
	s := a.deps.Projects
	a.reg(g, "GET", base, PermMember, "", func(c *gin.Context) {
		allowed, err := a.canGrantKeyTools(c)
		if err != nil {
			fail(c, err)
			return
		}
		actions := projectmcp.Actions()
		if drafts, err := a.canGrantDrafts(c); err != nil {
			fail(c, err)
			return
		} else if !drafts {
			delete(actions, "mp.draft")
		}
		if !allowed {
			maps.DeleteFunc(actions, func(grant string, _ []string) bool { return strings.HasPrefix(grant, "key.") })
		}
		items, err := s.Tokens(c.Request.Context(), projectActor(c))
		projectResult(c, gin.H{"items": items, "actions": actions}, err)
	})
	mutate := func(c *gin.Context) {
		if c.GetHeader("X-Workspace-Request") != "1" {
			httpx.ErrorL(c, 400, "请在工作台内操作")
			return
		}
		actor, ctx := projectActor(c), c.Request.Context()
		var id int64
		if c.Param("id") != "" {
			var ok bool
			id, ok = parseID(c, c.Param("id"))
			if !ok {
				return
			}
			if c.Request.Method == "POST" {
				oplog.SetDetail(c, gin.H{"token_id": c.Param("id")})
				projectResult(c, nil, s.Revoke(ctx, actor, id))
				return
			}
		}
		var token project.Token
		if !bind(c, &token) {
			return
		}
		if !projectmcp.ValidToken(token) {
			httpx.ErrorL(c, 400, "请核对令牌权限、前置读取权限和微信账号范围")
			return
		}
		if slices.Contains(token.Grants, "mp.draft") {
			allowed, err := a.canGrantDrafts(c)
			if err != nil {
				fail(c, err)
				return
			}
			if !allowed {
				httpx.ErrorL(c, 403, "当前无法授予开发草稿权限")
				return
			}
		}
		if slices.Contains(token.Grants, "key.read") {
			allowed, err := a.canGrantKeyTools(c)
			if err != nil {
				fail(c, err)
				return
			}
			if !allowed {
				httpx.ErrorL(c, 403, "当前无法授予密钥操作权限")
				return
			}
		}
		if len(token.AppIDs) > 0 {
			var uid *int64
			if currentMembership(c).Role == tenantperm.RoleUser {
				uid = &actor.UserID
			}
			profiles, err := a.deps.Profiles.ListProfilesForTenant(ctx, actor.TenantID, uid)
			if err != nil {
				fail(c, err)
				return
			}
			allowed := make(map[string]bool, len(profiles))
			for _, p := range profiles {
				allowed[p.AppID] = true
			}
			for _, app := range token.AppIDs {
				if !allowed[app] {
					httpx.ErrorL(c, 403, "微信账号不可访问")
					return
				}
			}
		}
		token.ID = id
		secret, err := s.SaveToken(ctx, actor, &token)
		out := gin.H{"id": strconv.FormatInt(token.ID, 10)}
		oplog.SetDetail(c, gin.H{"token_id": out["id"]})
		if secret != "" {
			out["secret"] = secret
		}
		projectResult(c, out, err)
	}
	a.reg(g, "POST", base, PermMember, "project.token.create", mutate)
	a.reg(g, "PUT", base+"/:id", PermMember, "project.token.update", mutate)
	a.reg(g, "POST", base+"/:id/revoke", PermMember, "project.token.revoke", mutate)
}
