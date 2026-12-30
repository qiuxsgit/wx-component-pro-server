package userapi

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/openaccount"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type OpenAccountService interface {
	Resolve(context.Context, string) (openaccount.Scope, error)
	Current(context.Context, openaccount.Scope) (openaccount.Snapshot, error)
	Apply(context.Context, openaccount.Scope, openaccount.Change) (openaccount.Snapshot, error)
}
type OpenAccountStore interface {
	ListMPUsers(context.Context, openaccount.Scope, string, int, int) (openaccount.MPUsers, error)
	List(context.Context, int64, []string, bool) ([]openaccount.Group, []openaccount.Relation, error)
	Rename(context.Context, int64, int64, string) error
	Delete(context.Context, int64, int64) error
}

func (a *API) registerOpenAccounts(g *gin.RouterGroup) {
	if a.deps.OpenAccounts == nil {
		return
	}
	const list = "/tenants/:tid/open-accounts"
	const base = "/tenants/:tid/authorizers/:appid/open-account/"
	a.reg(g, "GET", list, tenantperm.OpenAccountManage, "", a.listOpenAccounts)
	a.reg(g, "PUT", list+"/:id", PermOwner, oplog.ActionOpenAccountRename, a.renameOpenAccount)
	a.reg(g, "DELETE", list+"/:id", PermOwner, oplog.ActionOpenAccountDelete, a.deleteOpenAccount)
	a.reg(g, "POST", base+"refresh", PermCustom, oplog.ActionOpenAccountRefresh, a.changeOpenAccount("refresh"))
	a.reg(g, "POST", base+"create", tenantperm.OpenAccountManage, oplog.ActionOpenAccountCreate, a.changeOpenAccount("create"))
	a.reg(g, "POST", base+"bind", tenantperm.OpenAccountManage, oplog.ActionOpenAccountBind, a.changeOpenAccount("bind"))
	a.reg(g, "POST", base+"unbind", PermOwner, oplog.ActionOpenAccountUnbind, a.changeOpenAccount("unbind"))
}

type openRights struct{ owner, manage, authorize bool }

func (a *API) openRights(c *gin.Context) (openRights, error) {
	m := currentMembership(c)
	if m.Role == tenantperm.RoleOwner {
		return openRights{owner: true, manage: true, authorize: true}, nil
	}
	if m.Role != tenantperm.RoleAdmin {
		return openRights{}, nil
	}
	ctx := c.Request.Context()
	manage, err := a.deps.Management.HasPermission(ctx, m.Tenant.ID, m.Role, tenantperm.OpenAccountManage)
	if err != nil {
		return openRights{}, err
	}
	auth, err := a.deps.Management.HasPermission(ctx, m.Tenant.ID, m.Role, tenantperm.AuthorizerAuthorize)
	return openRights{manage: manage, authorize: auth}, err
}

func (r openRights) actions(rel openaccount.Relation) []string {
	out := []string{}
	if !rel.Allowed {
		if r.authorize {
			out = append(out, "reauthorize")
		}
		return out
	}
	if r.manage || r.authorize {
		out = append(out, "refresh")
	}
	if r.manage && rel.State == "unbound" {
		out = append(out, "create", "bind")
	}
	if r.owner && rel.State == "bound" {
		out = append(out, "unbind")
	}
	return out
}

func (a *API) listOpenAccounts(c *gin.Context) {
	rights, err := a.openRights(c)
	if err != nil {
		fail(c, err)
		return
	}
	if !rights.manage {
		fail(c, tenant.ErrForbidden)
		return
	}
	ctx, tid := c.Request.Context(), tenantID(c)
	profiles, err := a.deps.Profiles.ListProfilesForTenant(ctx, tid, nil)
	if err != nil {
		fail(c, err)
		return
	}
	apps := make([]string, 0, len(profiles))
	byID := make(map[string]authorizer.TenantSummary, len(profiles))
	for _, p := range profiles {
		if p.AuthStatus == authorizer.AuthStatusAuthorized && (p.AccountType == 1 || p.AccountType == 2) {
			apps = append(apps, p.AppID)
			byID[p.AppID] = p
		}
	}
	groups, relations, err := a.deps.OpenGroups.List(ctx, tid, apps, rights.owner)
	if err != nil {
		fail(c, err)
		return
	}
	type accountRow struct {
		openaccount.Relation
		Name        string   `json:"name"`
		AccountType int8     `json:"account_type"`
		ServiceType int8     `json:"service_type"`
		HeadImg     string   `json:"head_img"`
		Actions     []string `json:"actions"`
	}
	accounts := make([]accountRow, 0, len(relations))
	for _, rel := range relations {
		p := byID[rel.AppID]
		accounts = append(accounts, accountRow{rel, p.NickName, p.AccountType, p.ServiceType, p.HeadImg, rights.actions(rel)})
	}
	httpx.OK(c, gin.H{"groups": groups, "accounts": accounts})
}

func (a *API) renameOpenAccount(c *gin.Context) {
	if c.GetHeader("X-Workspace-Request") != "1" || c.ContentType() != "application/json" {
		httpx.ErrorL(c, 400, "请在工作台内操作")
		return
	}
	id, ok := parseID(c, c.Param("id"))
	if !ok {
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if c.ShouldBindJSON(&body) != nil || strings.TrimSpace(body.Name) == "" || utf8.RuneCountInString(body.Name) > 128 {
		httpx.ErrorL(c, 400, "名称须为 1 至 128 个字符")
		return
	}
	oplog.SetDetail(c, gin.H{"group_id": c.Param("id")})
	err := a.deps.OpenGroups.Rename(c.Request.Context(), tenantID(c), id, strings.TrimSpace(body.Name))
	if errors.Is(err, sql.ErrNoRows) {
		err = tenant.ErrNotFound
	}
	finish(c, err)
}

func (a *API) deleteOpenAccount(c *gin.Context) {
	if c.GetHeader("X-Workspace-Request") != "1" {
		httpx.ErrorL(c, 400, "请在工作台内操作")
		return
	}
	id, ok := parseID(c, c.Param("id"))
	if !ok {
		return
	}
	oplog.SetDetail(c, gin.H{"group_id": c.Param("id")})
	err := a.deps.OpenGroups.Delete(c.Request.Context(), tenantID(c), id)
	if errors.Is(err, openaccount.ErrInUse) {
		httpx.ErrorL(c, 409, err.Error())
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		err = tenant.ErrNotFound
	}
	finish(c, err)
}

var openAppIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

func (a *API) changeOpenAccount(action string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.GetHeader("X-Workspace-Request") != "1" || c.ContentType() != "application/json" {
			httpx.ErrorL(c, 400, "请在工作台内操作")
			return
		}
		if action == "refresh" {
			rights, err := a.openRights(c)
			if err != nil {
				fail(c, err)
				return
			}
			if !rights.manage && !rights.authorize {
				fail(c, tenant.ErrForbidden)
				return
			}
		}
		var body struct {
			Name         string `json:"name"`
			OpenAppID    string `json:"open_appid"`
			ConfirmAppID string `json:"confirm_appid"`
		}
		app := c.Param("appid")
		if c.ShouldBindJSON(&body) != nil || utf8.RuneCountInString(body.Name) > 128 ||
			(action == "bind" || action == "unbind") && !openAppIDPattern.MatchString(body.OpenAppID) ||
			action == "unbind" && body.ConfirmAppID != app {
			httpx.ErrorL(c, 400, "请核对名称、开放平台 AppID 和完整微信 AppID")
			return
		}
		ctx := c.Request.Context()
		svc := a.deps.OpenAccounts
		scope, err := svc.Resolve(ctx, app)
		if err != nil {
			openAccountError(c, err)
			return
		}
		if scope.TenantID != tenantID(c) {
			fail(c, tenant.ErrNotFound)
			return
		}
		var before openaccount.Snapshot
		after, err := svc.Apply(ctx, scope, openaccount.Change{Action: action, Name: strings.TrimSpace(body.Name), OpenAppID: body.OpenAppID, ConfirmAppID: body.ConfirmAppID, AuditBefore: &before})
		detail := gin.H{}
		if before.State != "" {
			detail["before_open_appid"] = before.OpenAppID
		}
		if after.State != "" {
			detail["after_open_appid"] = after.OpenAppID
			detail["state"] = after.State
		}
		oplog.SetDetail(c, detail)
		if err != nil {
			openAccountError(c, err)
			return
		}
		if after.State == "pending" {
			oplog.SetFailure(c, 50200)
		}
		httpx.OK(c, gin.H{"appid": app, "state": after.State, "open_appid": after.OpenAppID})
	}
}

func openAccountError(c *gin.Context, err error) {
	var api *wxopen.APIError
	switch {
	case errors.Is(err, openaccount.ErrChanged), errors.Is(err, openaccount.ErrBusy):
		httpx.ErrorL(c, 409, err.Error())
	case errors.Is(err, openaccount.ErrPermission):
		httpx.ErrorL(c, 403, openaccount.ErrPermission.Error())
	case errors.Is(err, openaccount.ErrInvalid):
		httpx.ErrorL(c, 400, openaccount.ErrInvalid.Error())
	case errors.As(err, &api):
		messages := map[int]string{89000: "微信账号已绑定，请刷新关系", 89001: "账号主体不一致", 89003: "微信不允许解绑该账号", 89004: "开放平台账号绑定数量已达上限", 89036: "目标账号来源或认证状态不符合绑定条件"}
		if msg, ok := messages[api.ErrCode]; ok {
			httpx.ErrorL(c, 409, msg)
			return
		}
		httpx.ErrorL(c, 502, openaccount.ErrUpstream.Error())
	case errors.Is(err, openaccount.ErrUpstream):
		httpx.ErrorL(c, 502, openaccount.ErrUpstream.Error())
	default:
		fail(c, err)
	}
}

// 认领已提交。核实失败仅影响关系展示，不撤销授权。
func (a *API) refreshClaim(ctx context.Context, tid int64, app string) {
	svc := a.deps.OpenAccounts
	if svc == nil {
		return
	}
	scope, err := svc.Resolve(ctx, app)
	if err == nil && scope.TenantID == tid {
		_, _ = svc.Apply(ctx, scope, openaccount.Change{Action: "refresh"})
	}
}
