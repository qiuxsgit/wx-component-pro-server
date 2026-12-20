package userapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/officialcontent"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/officialmenu"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func (a *legacyAPI) registerOfficialMenu(g *gin.RouterGroup) {
	svc := a.OfficialMenu
	if svc == nil {
		return
	}
	const base = "/tenants/:tid/authorizers/:appid/menu/"
	register := func(method, path string, perm tenantperm.Key, handle func(*gin.Context, officialmenu.Scope) (any, error)) {
		audit := ""
		if method == "POST" {
			audit = "oa.menu." + path
		}
		a.reg(g, method, base+path, perm, audit, func(c *gin.Context) {
			if perm == PermCustom {
				if err := a.checkMenuPermission(c); err != nil {
					fail(c, err)
					return
				}
			}
			if method == "POST" && c.GetHeader("X-Workspace-Request") != "1" {
				httpx.ErrorL(c, http.StatusBadRequest, "请在工作台内操作")
				return
			}
			q := officialmenu.Scope{TenantID: tenantID(c), AppID: c.Param("appid"), Actor: currentUser(c).Nickname}
			if q.Actor == "" {
				q.Actor = tenantActor(currentUser(c)).Name
			}
			profile, err := a.OfficialContent.Profiles.GetProfile(c.Request.Context(), q.AppID)
			if err != nil {
				menuError(c, err)
				return
			}
			if profile.AppID != q.AppID {
				fail(c, tenant.ErrNotFound)
				return
			}
			if profile.AccountType != 1 {
				menuError(c, officialcontent.ErrAccountType)
				return
			}
			q.Recheck = func(ctx context.Context) error {
				// 获取菜单锁后，使用锁内超时重新校验成员、角色、归属与分配。
				check := c.Copy()
				check.Request = c.Request.WithContext(ctx)
				return a.authorize(check, perm, true)
			}
			out, err := handle(c, q)
			if err != nil {
				menuError(c, err)
				return
			}
			httpx.OK(c, out)
		})
	}
	register("GET", "drafts", PermMember, func(c *gin.Context, q officialmenu.Scope) (any, error) { return svc.Drafts(c.Request.Context(), q) })
	register("GET", "live", PermMember, func(c *gin.Context, q officialmenu.Scope) (any, error) { return svc.Live(c.Request.Context(), q) })
	register("GET", "tags", PermCustom, func(c *gin.Context, q officialmenu.Scope) (any, error) {
		tags, err := svc.Tags(c.Request.Context(), q)
		return gin.H{"tags": tags}, err
	})
	register("POST", "match", PermCustom, func(c *gin.Context, q officialmenu.Scope) (any, error) {
		var in struct {
			UserID string `json:"user_id"`
		}
		if c.ShouldBindJSON(&in) != nil {
			return nil, officialmenu.ErrInvalidDraft
		}
		buttons, err := svc.Match(c.Request.Context(), q, in.UserID)
		return gin.H{"button": buttons}, err
	})
	register("POST", "save", tenantperm.OfficialMenuManage, func(c *gin.Context, q officialmenu.Scope) (any, error) {
		var d officialmenu.Draft
		if c.ShouldBindJSON(&d) != nil {
			return nil, officialmenu.ErrInvalidDraft
		}
		return svc.Save(c.Request.Context(), q, d)
	})
	operation := func(path string, perm tenantperm.Key, run func(context.Context, officialmenu.Scope, officialmenu.Operation) (officialmenu.State, error)) {
		register("POST", path, perm, func(c *gin.Context, q officialmenu.Scope) (any, error) {
			var op officialmenu.Operation
			if c.ShouldBindJSON(&op) != nil {
				return nil, officialmenu.ErrInvalidDraft
			}
			return run(c.Request.Context(), q, op)
		})
	}
	operation("import", tenantperm.OfficialMenuManage, svc.Import)
	operation("discard", tenantperm.OfficialMenuManage, svc.Discard)
	operation("publish", tenantperm.OfficialMenuPublish, svc.Publish)
	operation("remove", tenantperm.OfficialMenuPublish, svc.Remove)
	operation("resolve", tenantperm.OfficialMenuPublish, svc.Resolve)
}

func (a *legacyAPI) checkMenuPermission(c *gin.Context) error {
	role := currentMembership(c).Role
	if role == tenantperm.RoleOwner {
		return nil
	}
	for _, key := range []tenantperm.Key{tenantperm.OfficialMenuManage, tenantperm.OfficialMenuPublish} {
		ok, err := a.deps.Management.HasPermission(c.Request.Context(), tenantID(c), role, key)
		if err != nil || ok {
			return err
		}
	}
	return tenant.ErrForbidden
}

func menuError(c *gin.Context, err error) {
	var api *wxopen.APIError
	switch {
	case errors.Is(err, officialmenu.ErrInvalidDraft):
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
	case errors.Is(err, officialmenu.ErrConflict), errors.Is(err, officialmenu.ErrPending):
		httpx.ErrorL(c, http.StatusConflict, err.Error())
	case errors.Is(err, authorizer.ErrNotFound):
		fail(c, tenant.ErrNotFound)
	case errors.Is(err, officialcontent.ErrAccountType):
		contentError(c, officialcontent.ErrAccountType)
	case errors.Is(err, officialcontent.ErrPermission):
		contentError(c, officialcontent.ErrPermission)
	case errors.Is(err, officialcontent.ErrReauthorize), errors.Is(err, authorizer.ErrNeedReauth):
		contentError(c, officialcontent.ErrReauthorize)
	case errors.Is(err, tenant.ErrForbidden), errors.Is(err, tenant.ErrNotFound), errors.Is(err, tenant.ErrNotMember), errors.Is(err, errTenantDisabled):
		fail(c, err)
	case errors.As(err, &api):
		// 微信错误原文可能回显 OpenID 或凭据。
		if wxopen.IsTokenInvalid(err) || api.ErrCode == 48001 || api.ErrCode == 48004 || api.ErrCode == 61007 {
			httpx.ErrorL(c, http.StatusForbidden, "微信未授予对应能力，请检查公众号权限或重新授权")
			return
		}
		reason := "微信菜单操作失败"
		switch api.ErrCode {
		case 40003:
			reason = "OpenID 无效，请确认粉丝已关注当前公众号且 OpenID 属于此账号"
		case 40007:
			reason = "素材 ID 无效，请重新选择当前公众号的素材"
		case 40054:
			reason = "子菜单链接域名无效，请检查跳转地址"
		case 40055:
			reason = "菜单链接域名无效，请检查跳转地址"
		case 65316:
			reason = "个性化菜单跳转链接最多使用 3 个域名，请减少域名数量"
		case 65320:
			reason = "个性化菜单包含不支持的匹配条件，请仅使用粉丝标签和客户端类型"
		}
		httpx.ErrorL(c, http.StatusBadGateway, fmt.Sprintf("%s（%d）", reason, api.ErrCode))
	default:
		httpx.Fail(c, http.StatusInternalServerError, "暂时无法读取或保存公众号菜单，请稍后重试", fmt.Errorf("menu operation failed (%T)", err))
	}
}
