package userapi

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-common/accesskey"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/filestorage"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/openaccount"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

// OAIntegration is an independently configured service caller, not a workspace key.
type OAIntegration struct {
	Messages     OAMessageStore
	SyncAccounts func(context.Context, string) ([]authorizer.SyncAccount, error)
	Key, Secret  string
	Storage      func(context.Context) (*filestorage.Service, error)
	Invalidate   func(context.Context, string) error
	PublicSite   func(context.Context) (platformsetting.PublicSite, error)
	Origins      func(context.Context) (platformsetting.ConsoleOrigins, error)
	Profiles     interface {
		GetProfile(context.Context, string) (*authorizer.Profile, error)
		OABinding(context.Context, int64, string) (string, error)
		ListOAProfiles(context.Context, int64, *int64) ([]authorizer.TenantSummary, error)
	}
	Platform interface {
		Ready(context.Context) error
		ComponentAppID() string
		OAAuthorizerToken(context.Context, string) (string, error)
	}
	Exchange func(context.Context, string, string) (wxopen.OfficialIdentity, error)
}

type oaScope struct {
	TenantID   string `json:"tenant_id"`
	AppID      string `json:"appid"`
	Capability string `json:"capability,omitempty"`
	Binding    string `json:"binding,omitempty"`
}

func (a *API) registerOA(g, protected *gin.RouterGroup) {
	cfg := a.deps.OA
	a.reg(protected, "GET", "/tenants/:tid/oa-entry", PermMember, "", a.oaEntry)
	a.reg(protected, "GET", "/tenants/:tid/authorizers/:appid/oa-entry", PermMember, "", a.oaEntry)
	if cfg.Key == "" || cfg.Secret == "" {
		return
	}
	// 先建内部路由表，后续 reg 将允许的工作台路由同时挂入此表。
	a.oaRoutes = gin.New()
	a.oaRoutes.RedirectTrailingSlash = false
	a.oaRoutes.Use(a.requireOAOperator)
	a.registerTextAI(a.oaRoutes.Group(""))
	a.oaRoutes.NoRoute(func(c *gin.Context) { fail(c, tenant.ErrForbidden) })
	if cfg.PublicSite != nil {
		g.POST("/internal/oa/site", a.oaSite)
	}
	if cfg.Origins != nil {
		g.POST("/internal/oa/origins", a.oaOrigins)
		a.reg(protected, "POST", "/tenants/:tid/oa-entry", PermMember, "oa.handoff", a.issueOA)
		a.reg(protected, "POST", "/tenants/:tid/authorizers/:appid/oa-entry", PermMember, "oa.handoff", a.issueOA)
		g.POST("/internal/oa/handoff", a.redeemOA)
	}
	g.POST("/internal/oa/workspace-session", a.oaWorkspaceSession)
	g.POST("/internal/oa/session", a.oaSession)
	g.POST("/internal/oa/task-access", a.oaTaskAccess)
	g.POST("/internal/oa/message-access", a.oaMessageAccess)
	g.POST("/internal/oa/mcp-access", a.oaMCPAccess)
	g.POST("/internal/oa/mcp-confirm", a.oaMCPConfirm)
	if cfg.SyncAccounts != nil {
		g.POST("/internal/oa/sync-accounts", func(c *gin.Context) {
			var in struct {
				After string `json:"after"`
			}
			if !a.readOARequest(c, &in) {
				return
			}
			accounts, err := cfg.SyncAccounts(c.Request.Context(), in.After)
			if err != nil {
				fail(c, err)
				return
			}
			httpx.OK(c, accounts)
		})
	}
	a.registerOAImages(g)
	g.POST("/internal/oa/storage", a.oaStorage)
	g.POST("/internal/oa/audit", a.oaAudit)
	g.POST("/internal/oa/operations", a.oaOperations)
	g.POST("/internal/oa/account", a.oaAccount)
	g.POST("/internal/oa/authorizer-token", a.oaToken)
	if cfg.Exchange != nil {
		g.POST("/internal/oa/oauth-exchange", a.oaOAuthExchange)
	}
}

func (a *API) oaSite(c *gin.Context) {
	if !a.readOARequest(c, &struct{}{}) {
		return
	}
	site, err := a.deps.OA.PublicSite(c.Request.Context())
	if err != nil {
		fail(c, err)
		return
	}
	httpx.OK(c, site)
}

func (a *API) oaOrigins(c *gin.Context) {
	if !a.readOARequest(c, &struct{}{}) {
		return
	}
	origins, err := a.deps.OA.Origins(c.Request.Context())
	if err != nil {
		fail(c, err)
		return
	}
	httpx.OK(c, origins)
}

func (a *API) oaEntry(c *gin.Context) {
	if a.deps.OA.Key == "" || a.deps.OA.Secret == "" {
		httpx.OK(c, gin.H{"enabled": false})
		return
	}
	if app, accountRoute := c.Params.Get("appid"); accountRoute {
		if !keyIdentifier.MatchString(app) {
			fail(c, tenant.ErrForbidden)
			return
		}
		if _, err := a.oaBinding(c.Request.Context(), tenantID(c), app, ""); err != nil {
			fail(c, err)
			return
		}
	}
	if a.deps.OA.Origins == nil {
		httpx.OK(c, gin.H{"enabled": false})
		return
	}
	origins, err := a.deps.OA.Origins(c.Request.Context())
	if err != nil {
		fail(c, err)
		return
	}
	if !origins.ValidForOA() {
		httpx.OK(c, gin.H{"enabled": false})
		return
	}
	httpx.OK(c, gin.H{"enabled": true, "oa_origin": origins.OA})
}

func (a *API) readOARequest(c *gin.Context, target any) bool {
	return a.readOARequestLimit(c, target, 4096)
}

func (a *API) readOARequestLimit(c *gin.Context, target any, limit int64) bool {
	sig, err := accesskey.Parse(c.Request.Header, time.Now())
	if err != nil || sig.Key != a.deps.OA.Key {
		httpx.ErrorL(c, 401, "服务签名无效")
		return false
	}
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, limit))
	if err != nil || c.Request.URL.ForceQuery || c.Request.URL.RawQuery != "" {
		httpx.ErrorL(c, 400, "请求格式无效")
		return false
	}
	if !sig.Verify(c.Request, body, a.deps.OA.Secret) {
		httpx.ErrorL(c, 401, "服务签名无效")
		return false
	}
	fresh, err := a.deps.Cache.SetNX(c.Request.Context(), "wxcp:oa-service-nonce:"+sig.Key+":"+sig.Nonce, "1", accesskey.NonceTTL)
	if err != nil {
		fail(c, err)
		return false
	}
	if !fresh {
		httpx.ErrorL(c, 401, "服务请求已使用")
		return false
	}
	if json.Unmarshal(body, target) != nil {
		httpx.ErrorL(c, 400, "请求格式无效")
		return false
	}
	return true
}

// 未返回 verify_type_info 时，Go 零值与微信认证的编码相同，须查看微信原文。
func oaVerified(p *authorizer.Profile) bool {
	var raw struct {
		Verify struct {
			ID *int `json:"id"`
		} `json:"verify_type_info"`
	}
	return json.Unmarshal(p.RawInfo, &raw) == nil && raw.Verify.ID != nil && *raw.Verify.ID == 0
}

func (a *API) oaBinding(ctx context.Context, tid int64, appID, expected string) (string, error) {
	binding, err := a.deps.OA.Profiles.OABinding(ctx, tid, appID)
	if errors.Is(err, authorizer.ErrNotFound) || err == nil && (binding == "" || expected != "" && binding != expected) {
		return "", tenant.ErrForbidden
	}
	return binding, err
}

func (a *API) checkOAAccount(ctx context.Context, in oaScope) (string, *authorizer.Profile, error) {
	tid, ok := positiveID(in.TenantID)
	if !ok || !keyIdentifier.MatchString(in.AppID) || (in.Capability != "oauth" && in.Capability != "jssdk" && in.Capability != "operations") {
		return "", nil, tenant.ErrForbidden
	}
	binding, err := a.oaBinding(ctx, tid, in.AppID, in.Binding)
	if err != nil {
		return "", nil, err
	}
	p, err := a.deps.OA.Profiles.GetProfile(ctx, in.AppID)
	if errors.Is(err, authorizer.ErrNotFound) {
		return "", nil, tenant.ErrForbidden
	}
	if err != nil {
		return "", nil, err
	}
	const webServicePermission = 4
	if p.AppID != in.AppID || p.AccountType != 1 || p.AuthStatus != authorizer.AuthStatusAuthorized || in.Capability != "operations" && !slices.Contains(p.FuncIDs, webServicePermission) {
		return "", nil, tenant.ErrForbidden
	}
	binding, err = a.oaBinding(ctx, tid, in.AppID, binding)
	return binding, p, err
}

// 仅在 checkOAAccount 核验后使用，归属取已经核验的版本。
func (a *API) oaSnapshot(ctx context.Context, in oaScope, binding string) (openaccount.Snapshot, error) {
	if a.deps.OpenAccounts == nil {
		return openaccount.Snapshot{State: "unmanaged"}, nil
	}
	tid, _ := positiveID(in.TenantID)
	return a.deps.OpenAccounts.Current(ctx, openaccount.Scope{TenantID: tid, AppID: in.AppID, Ownership: binding})
}

func (a *API) oaAccount(c *gin.Context) {
	var in oaScope
	if !a.readOARequest(c, &in) {
		return
	}
	ctx := c.Request.Context()
	binding, profile, err := a.checkOAAccount(ctx, in)
	if err != nil {
		fail(c, err)
		return
	}
	if err := a.deps.OA.Platform.Ready(ctx); err != nil {
		fail(c, err)
		return
	}
	snap, err := a.oaSnapshot(ctx, in, binding)
	if err != nil {
		fail(c, err)
		return
	}
	result := gin.H{"component_appid": a.deps.OA.Platform.ComponentAppID(), "binding": binding, "open_account": snap}
	if in.Capability == "operations" {
		result["func_ids"] = profile.FuncIDs
		result["service_account"] = profile.ServiceType == 2
		result["verified"] = oaVerified(profile)
	}
	httpx.OK(c, result)
}

func (a *API) oaToken(c *gin.Context) {
	var in struct {
		oaScope
		Invalidate bool `json:"invalidate"`
	}
	if !a.readOARequest(c, &in) {
		return
	}
	ctx := c.Request.Context()
	if (in.Capability != "jssdk" && in.Capability != "operations") || in.Binding == "" {
		fail(c, tenant.ErrForbidden)
		return
	}
	if _, _, err := a.checkOAAccount(ctx, in.oaScope); err != nil {
		fail(c, err)
		return
	}
	if in.Invalidate {
		if in.Capability != "operations" || a.deps.OA.Invalidate == nil {
			fail(c, tenant.ErrForbidden)
			return
		}
		if err := a.deps.OA.Invalidate(ctx, in.AppID); err != nil {
			oaTokenError(c, err)
			return
		}
		httpx.OK(c, gin.H{})
		return
	}
	token, err := a.deps.OA.Platform.OAAuthorizerToken(ctx, in.AppID)
	if err != nil {
		oaTokenError(c, err)
		return
	}
	if _, _, err := a.checkOAAccount(ctx, in.oaScope); err != nil {
		fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"access_token": token})
}

func oaTokenError(c *gin.Context, err error) {
	var upstream *wxopen.APIError
	if errors.As(err, &upstream) && upstream.ErrCode == 61004 {
		httpx.ErrorS(c, httpx.SubOAIPDenied, "微信拒绝了当前服务商出口 IP")
		return
	}
	httpx.Fail(c, 502, "获取微信令牌失败", errors.New("OA authorizer token unavailable"))
}

func (a *API) oaOAuthExchange(c *gin.Context) {
	var in struct {
		oaScope
		Code string `json:"code"`
	}
	if !a.readOARequest(c, &in) {
		return
	}
	if in.Code == "" || len(in.Code) > 256 || in.Binding == "" {
		httpx.ErrorL(c, 400, "无效的微信授权码")
		return
	}
	in.Capability = "oauth"
	ctx := c.Request.Context()
	if _, _, err := a.checkOAAccount(ctx, in.oaScope); err != nil {
		fail(c, err)
		return
	}
	before, err := a.oaSnapshot(ctx, in.oaScope, in.Binding)
	if err != nil {
		fail(c, err)
		return
	}
	if before.State == "pending" {
		httpx.ErrorL(c, 409, "开放平台绑定待核实，请稍后重试")
		return
	}
	id, err := a.deps.OA.Exchange(ctx, in.AppID, in.Code)
	if errors.Is(err, wxopen.ErrOfficialOAuthIdentity) {
		httpx.ErrorS(c, httpx.SubOAInvalidIdentity, "微信网页授权身份校验失败")
		return
	}
	if err != nil {
		httpx.Fail(c, 502, "暂时无法完成微信授权", errors.New("OA WeChat identity unavailable"))
		return
	}
	if _, _, err := a.checkOAAccount(ctx, in.oaScope); err != nil {
		fail(c, err)
		return
	}
	after, err := a.oaSnapshot(ctx, in.oaScope, in.Binding)
	if err != nil {
		fail(c, err)
		return
	}
	if before != after {
		httpx.ErrorL(c, 409, "开放平台绑定已变化，请重新授权")
		return
	}
	httpx.OK(c, gin.H{"openid": id.OpenID, "unionid": id.UnionID, "open_account": after})
}

type oaSessionRequest struct {
	oaScope
	Session string `json:"session"`
}

func (a *API) resolveOAOperator(c *gin.Context, in oaSessionRequest) (string, error) {
	if !keyIdentifier.MatchString(in.AppID) {
		return "", tenant.ErrForbidden
	}
	return a.resolveOASession(c, in)
}

func (a *API) resolveOASession(c *gin.Context, in oaSessionRequest) (string, error) {
	ctx := c.Request.Context()
	if a.deps.OA.Origins == nil || !oaHex.MatchString(in.Session) {
		return "", usersession.ErrNoSession
	}
	origins, err := a.deps.OA.Origins(ctx)
	if err != nil {
		return "", err
	}
	if !origins.ValidForOA() {
		return "", usersession.ErrNoSession
	}
	key := oaRefKey(origins, in.Session)
	value, exists, err := a.deps.Cache.Get(ctx, key)
	if err != nil {
		return "", err
	}
	session, generation, ok := strings.Cut(value, ":")
	if !exists || !ok || subtle.ConstantTimeCompare([]byte(generation), []byte(in.Session[32:])) != 1 {
		return "", usersession.ErrNoSession
	}

	row, err := a.resolveUser(ctx, session)
	if err != nil {
		return "", err
	}
	id, ok := positiveID(in.TenantID)
	if !ok {
		return "", tenant.ErrForbidden
	}

	if err := a.authorizeTenantApp(c, id, row.ID, PermMember, in.AppID); err != nil {
		return "", err
	}
	var binding string
	if in.AppID != "" {
		binding, err = a.oaBinding(ctx, id, in.AppID, in.Binding)
		if err != nil {
			return "", err
		}
	}
	refreshed, err := a.deps.Cache.RefreshIfEqual(ctx, key, value, usersession.TTL)
	if err != nil {
		return "", err
	}
	if !refreshed {
		return "", usersession.ErrNoSession
	}
	c.Set(userKey, row)
	return binding, nil
}

// oaTaskAccess 只核验任务创建人的当前身份。OA 在执行每项操作前核对返回的权限。
func (a *API) oaTaskAccess(c *gin.Context) {
	var in struct {
		oaScope
		UserID string `json:"user_id"`
	}
	if !a.readOARequest(c, &in) {
		return
	}
	tid, validTenant := positiveID(in.TenantID)
	uid, validUser := positiveID(in.UserID)
	if !validTenant || !validUser || in.Binding == "" || !keyIdentifier.MatchString(in.AppID) {
		fail(c, tenant.ErrForbidden)
		return
	}
	row, err := a.deps.Accounts.GetByID(c.Request.Context(), uid)
	if errors.Is(err, account.ErrNotFound) || err == nil && row.Status != account.StatusActive {
		fail(c, tenant.ErrForbidden)
		return
	}
	if err != nil {
		fail(c, err)
		return
	}
	if err := a.authorizeTenantApp(c, tid, uid, PermMember, in.AppID); err != nil {
		fail(c, err)
		return
	}
	c.Set(userKey, row)
	result, err := a.oaOperatorData(c, in.oaScope)
	if err != nil {
		fail(c, err)
		return
	}
	httpx.OK(c, result)
}

func (a *API) oaOperatorData(c *gin.Context, in oaScope) (gin.H, error) {
	row := currentUser(c)
	perms, err := a.permissions(c, currentMembership(c).Role)
	if err != nil {
		return nil, err
	}
	in.Capability = "operations"
	binding, profile, err := a.checkOAAccount(c.Request.Context(), in)
	if err != nil {
		return nil, err
	}
	snap, err := a.oaSnapshot(c.Request.Context(), in, binding)
	if err != nil {
		return nil, err
	}
	actor := row.Nickname
	if actor == "" {
		actor = tenantActor(row).Name
	}
	return gin.H{
		"open_account": snap,
		"actor":        actor, "permissions": perms, "func_ids": profile.FuncIDs, "binding": binding,
		"operator_id": strconv.FormatInt(row.ID, 10), "service_account": profile.ServiceType == 2, "verified": oaVerified(profile),
	}, nil
}

func (a *API) oaSession(c *gin.Context) {
	var in oaSessionRequest
	if !a.readOARequest(c, &in) {
		return
	}
	binding, err := a.resolveOAOperator(c, in)
	if err != nil {
		fail(c, err)
		return
	}
	ctx, row, id := c.Request.Context(), currentUser(c), tenantID(c)
	membership := currentMembership(c)
	role := membership.Role
	canManage := role == tenantperm.RoleOwner
	if role == tenantperm.RoleAdmin {
		canManage, err = a.deps.Management.HasPermission(ctx, id, role, tenantperm.OfficialAccessKeyManage)
		if err != nil {
			fail(c, err)
			return
		}
	}
	accounts, err := a.oaVisibleAccounts(ctx, id, row.ID, role, false)
	if err != nil {
		fail(c, err)
		return
	}
	in.Binding = binding
	result, err := a.oaOperatorData(c, in.oaScope)
	if err != nil {
		fail(c, err)
		return
	}
	if a.deps.OfficialAIAvailable != nil {
		available, _ := a.deps.OfficialAIAvailable(ctx)
		result["ai_available"] = available
	}
	result["session_max_age"] = int(usersession.TTL.Seconds())
	result["nickname"] = row.Nickname
	result["phone_masked"] = account.MaskPhone(row.Phone)
	result["workspace_name"] = membership.Tenant.Name
	result["can_manage_keys"] = canManage
	result["accounts"] = accounts
	httpx.OK(c, result)
}

func (a *API) oaVisibleAccounts(ctx context.Context, id, uid int64, role tenantperm.Role, includeBinding bool) ([]gin.H, error) {
	var assignedTo *int64
	if role == tenantperm.RoleUser {
		assignedTo = &uid
	}
	profiles, err := a.deps.OA.Profiles.ListOAProfiles(ctx, id, assignedTo)
	if err != nil {
		return nil, err
	}
	accounts := make([]gin.H, 0, len(profiles))
	for _, p := range profiles {
		if p.AccountType != 1 || p.AuthStatus != authorizer.AuthStatusAuthorized {
			continue
		}
		kind := "公众号"
		if p.ServiceType == 2 {
			kind = "服务号"
		}
		item := gin.H{"appid": p.AppID, "name": p.NickName, "type": kind, "head_img": p.HeadImg}
		if includeBinding {
			item["binding"] = p.Binding
		}
		accounts = append(accounts, item)
	}
	return accounts, nil
}

func (a *API) oaWorkspaceSession(c *gin.Context) {
	var in struct {
		oaSessionRequest
		CreatorID string `json:"creator_id"`
	}
	if !a.readOARequest(c, &in) {
		return
	}
	if in.AppID != "" || in.Binding != "" || in.Capability != "" {
		fail(c, tenant.ErrForbidden)
		return
	}
	if _, err := a.resolveOASession(c, in.oaSessionRequest); err != nil {
		fail(c, err)
		return
	}
	ctx, id, row := c.Request.Context(), tenantID(c), currentUser(c)
	m := currentMembership(c)
	perms, err := a.permissions(c, m.Role)
	if err != nil {
		fail(c, err)
		return
	}
	accounts, err := a.oaVisibleAccounts(ctx, id, row.ID, m.Role, true)
	if err != nil {
		fail(c, err)
		return
	}
	result := gin.H{"operator_id": strconv.FormatInt(row.ID, 10), "workspace_name": m.Tenant.Name, "role": m.Role.String(), "permissions": perms, "accounts": accounts, "session_max_age": int(usersession.TTL.Seconds())}
	if in.CreatorID != "" {
		uid, ok := positiveID(in.CreatorID)
		if !ok || (m.Role != tenantperm.RoleOwner && m.Role != tenantperm.RoleAdmin) || !slices.Contains(perms, tenantperm.OfficialContentManage) {
			fail(c, tenant.ErrForbidden)
			return
		}
		canEdit, err := a.oaCreatorCanEdit(c, id, uid)
		if err != nil {
			fail(c, err)
			return
		}
		result["can_take_over"] = !canEdit && uid != row.ID
	}
	httpx.OK(c, result)
}

// 仅用于已共享选题。查询失败不能据此认定创建人已失权。
func (a *API) oaCreatorCanEdit(c *gin.Context, id, uid int64) (bool, error) {
	ctx := c.Request.Context()
	row, err := a.deps.Accounts.GetByID(ctx, uid)
	if errors.Is(err, account.ErrNotFound) || err == nil && row.Status != account.StatusActive {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	m, err := a.deps.Management.GetMember(ctx, id, uid)
	if errors.Is(err, tenant.ErrNotMember) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	perms, err := a.permissions(c, m.Role)
	if err != nil || !slices.Contains(perms, tenantperm.OfficialContentManage) {
		return false, err
	}
	accounts, err := a.oaVisibleAccounts(ctx, id, uid, m.Role, true)
	return len(accounts) > 0, err
}
