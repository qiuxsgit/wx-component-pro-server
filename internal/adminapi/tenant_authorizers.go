package adminapi

import (
	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

// TenantAuthorizers exposes only operations on an already scoped authorizer.
type TenantAuthorizers struct{ api API }

func (a *API) TenantAuthorizers() TenantAuthorizers { return TenantAuthorizers{api: *a} }

// WithOwnershipCheck binds the tenant's operation-boundary check to this copy of the shared handlers.
func (h TenantAuthorizers) WithOwnershipCheck(check func(*gin.Context) bool) TenantAuthorizers {
	h.api.recheckOwnership = check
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
	return []AuthorizerRoute{
		{"GET", "", member, a.getAuthorizer},
		{"GET", "/funcinfo", member, a.getAuthorizerFuncInfo},
		{"GET", "/slots", member, a.mpSlots},
		{"GET", "/versions", member, a.mpVersions},
		{"GET", "/audits", member, a.mpAudits},
		{"GET", "/history-versions", member, a.mpHistoryVersions},
		{"GET", "/qrcode", member, a.mpQRCode},
		{"GET", "/domain", member, a.mpGetDomain},
		{"GET", "/privacy", member, a.mpGetPrivacy},
		{"GET", "/endpoint", tenantperm.DispatchManage, func(c *gin.Context) { id := tenantID(c); a.getEndpointFor(c, &id) }},
		{"POST", "/audit", tenantperm.MPAudit, a.mpSubmitAudit},
		{"DELETE", "/audit", tenantperm.MPAudit, a.mpWithdrawAudit},
		{"POST", "/sync", tenantperm.MPAudit, a.mpSync},
		{"POST", "/release", tenantperm.MPRelease, a.mpRelease},
		{"POST", "/revert", tenantperm.MPRelease, a.mpRevert},
		{"POST", "/domain", tenantperm.MPDomain, a.mpSetDomain},
		{"POST", "/privacy", tenantperm.MPPrivacy, a.mpSetPrivacy},
		{"PUT", "/endpoint", tenantperm.DispatchManage, func(c *gin.Context) { id := tenantID(c); a.saveEndpoint(c, &id) }},
		{"DELETE", "/endpoint", tenantperm.DispatchManage, func(c *gin.Context) { id := tenantID(c); a.deleteEndpointFor(c, &id) }},
		{"POST", "/endpoint/secret", tenantperm.DispatchManage, func(c *gin.Context) { id := tenantID(c); a.rotateEndpointFor(c, &id) }},
		{"POST", "/token/refresh", tenantperm.TokenRefresh, h.refreshToken},
	}
}

// CommitIfVisible validates the parsed template ID before invoking the upload service.
// The visibility check writes the error envelope when it denies a request.
func (h TenantAuthorizers) CommitIfVisible(visible func(*gin.Context, int64) bool) gin.HandlerFunc {
	return func(c *gin.Context) { h.api.commit(c, visible) }
}

func (h TenantAuthorizers) CallbackEvents(c *gin.Context, scope callback.TenantScope) {
	h.api.callbackEvents(c, &scope)
}
func (h TenantAuthorizers) CallbackDetail(c *gin.Context, scope callback.TenantScope) {
	h.api.callbackDetail(c, &scope)
}
func (h TenantAuthorizers) ReplayEvent(c *gin.Context, scope callback.TenantScope) {
	h.api.replayEvent(c, &scope)
}
