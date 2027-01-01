package adminapi

import (
	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

// TenantAuthorizers exposes only operations on an already scoped authorizer.
type TenantAuthorizers struct {
	userID            func(*gin.Context) int64
	recheck           func(*gin.Context, tenantperm.Key) error
	api               API
	canRelease        func(*gin.Context) bool
	screenshotVisible func(*gin.Context) bool
}

func (a *API) TenantAuthorizers() TenantAuthorizers { return TenantAuthorizers{api: *a} }

// WithWriteChecks 绑定租户的账号归属复核和提审时附加的发布权限检查。
func (h TenantAuthorizers) WithWriteChecks(check, canRelease func(*gin.Context) bool) TenantAuthorizers {
	h.api.recheckOwnership = check
	h.canRelease = canRelease
	return h
}

func (h TenantAuthorizers) WithSubscribeChecks(userID func(*gin.Context) int64, recheck func(*gin.Context, tenantperm.Key) error) TenantAuthorizers {
	h.userID, h.recheck = userID, recheck
	return h
}

// WithScreenshotCheck 绑定签发前后复核会话、账号归属和成员分配的检查。
func (h TenantAuthorizers) WithScreenshotCheck(visible func(*gin.Context) bool) TenantAuthorizers {
	h.screenshotVisible = visible
	return h
}

func (a *API) allowAuthorizerWrite(c *gin.Context) bool {
	return a.recheckOwnership == nil || a.recheckOwnership(c)
}

type AuthorizerRoute struct {
	Method, Path string
	Permission   tenantperm.Key
	Handler      gin.HandlerFunc
}

// Routes are relative to the tenant's /authorizers/:appid. userapi adds scope and audit.
func (h TenantAuthorizers) Routes(member tenantperm.Key, tenantID func(*gin.Context) int64) []AuthorizerRoute {
	a := &h.api
	routes := append(a.mpSettingsRoutes(member), a.subscribeRoutes(member, h.userID, h.recheck)...)
	routes = append(routes, a.screenshotRoutes(member, h.screenshotVisible)...)
	return append(routes, []AuthorizerRoute{
		{"GET", "", member, a.getAuthorizer},
		{"GET", "/funcinfo", member, a.getAuthorizerFuncInfo},
		{"GET", "/slots", member, a.mpSlots},
		{"GET", "/versions", member, a.mpVersions},
		{"GET", "/audits", member, a.mpAudits},
		{"GET", "/history-versions", member, a.mpHistoryVersions},
		{"GET", "/qrcode", member, a.mpQRCode},
		{"GET", "/privacy", member, a.mpGetPrivacy},
		{"POST", "/privacy", tenantperm.MPPrivacyManage, a.mpSetPrivacy},
		{"POST", "/privacy/file", tenantperm.MPPrivacyManage, a.mpUploadPrivacyFile},
		{"GET", "/endpoint", tenantperm.DispatchManage, func(c *gin.Context) { id := tenantID(c); a.getEndpointFor(c, &id) }},
		{"POST", "/audit", tenantperm.MPAudit, func(c *gin.Context) { a.mpSubmitAudit(c, h.canRelease) }},
		{"PUT", "/versions/:id/auto-release", tenantperm.MPRelease, a.mpSetAutoRelease},
		{"DELETE", "/audit", tenantperm.MPAudit, a.mpWithdrawAudit},
		{"POST", "/sync", tenantperm.MPAudit, a.mpSync},
		{"POST", "/release", tenantperm.MPRelease, a.mpRelease},
		{"POST", "/revert", tenantperm.MPRelease, a.mpRevert},
		{"PUT", "/endpoint", tenantperm.DispatchManage, func(c *gin.Context) { id := tenantID(c); a.saveEndpoint(c, &id) }},
		{"DELETE", "/endpoint", tenantperm.DispatchManage, func(c *gin.Context) { id := tenantID(c); a.deleteEndpointFor(c, &id) }},
		{"POST", "/endpoint/secret", tenantperm.DispatchManage, func(c *gin.Context) { id := tenantID(c); a.rotateEndpointFor(c, &id) }},
		{"POST", "/token/refresh", tenantperm.TokenRefresh, h.refreshToken},
	}...)
}

// CommitIfVisible validates the parsed template ID before invoking the upload service.
// The visibility check writes the error envelope when it denies a request.
func (h TenantAuthorizers) CommitIfVisible(visible func(*gin.Context, int64) bool) gin.HandlerFunc {
	return func(c *gin.Context) { h.api.commit(c, visible) }
}
