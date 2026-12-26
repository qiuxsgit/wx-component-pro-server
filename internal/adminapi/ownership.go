package adminapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
)

func parseTenantID(c *gin.Context, raw string) (*int64, bool) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		httpx.ErrorL(c, http.StatusBadRequest, "tenant_id 须为正整数")
		return nil, false
	}
	return &id, true
}

func queryTenantID(c *gin.Context) (*int64, bool) {
	q, err := url.ParseQuery(c.Request.URL.RawQuery)
	if err != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "查询参数格式不合法")
		return nil, false
	}
	if !q.Has("tenant_id") {
		return nil, true
	}
	return parseTenantID(c, q.Get("tenant_id"))
}

func jsonID(id *int64) any {
	if id == nil {
		return nil
	}
	return strconv.FormatInt(*id, 10)
}

func (a *API) moveOwnership(c *gin.Context) {
	app, ok := appIDParam(c)
	if !ok {
		return
	}
	var body struct {
		TenantID json.RawMessage `json:"tenant_id"`
	}
	if c.ShouldBindJSON(&body) != nil || len(body.TenantID) == 0 {
		httpx.ErrorL(c, http.StatusBadRequest, "请提供 tenant_id 或 null")
		return
	}
	var text *string
	if json.Unmarshal(body.TenantID, &text) != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "tenant_id 须为字符串或 null")
		return
	}
	var id *int64
	if text != nil {
		id, ok = parseTenantID(c, *text)
		if !ok {
			return
		}
	}
	oplog.SetDetail(c, map[string]any{"requested_tenant_id": jsonID(id)})
	change, err := a.d.Profiles.MoveOwnership(c.Request.Context(), app, id)
	if err != nil {
		ownershipError(c, err)
		return
	}
	auditOwnership(c, app, change)
	httpx.NoData(c)
}

func auditOwnership(c *gin.Context, app string, change authorizer.OwnershipChange) {
	tid := change.Previous
	if tid == nil {
		tid = change.Current
	}
	oplog.SetTarget(c, oplog.Target{TenantID: tid, AppID: app})
	oplog.SetDetail(c, map[string]any{"previous_tenant_id": jsonID(change.Previous), "current_tenant_id": jsonID(change.Current)})
}

func ownershipError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, tenant.ErrNotFound):
		httpx.ErrorS(c, httpx.SubNotFound, "租户不存在")
	case errors.Is(err, authorizer.ErrNotFound):
		httpx.ErrorS(c, httpx.SubNotFound, "授权方不存在")
	case errors.Is(err, authorizer.ErrFilingActive):
		httpx.ErrorL(c, http.StatusConflict, "该账号有未结束的认证或备案，暂不能解除归属或迁移。请前往「认证与备案」查看进度")
	case errors.Is(err, authorizer.ErrOwnedByOther):
		httpx.ErrorS(c, httpx.SubAuthorizerOwnedByOther, "该账号已被其他租户管理，请联系平台")
	default:
		httpx.Fail(c, http.StatusInternalServerError, "授权方归属操作失败", err)
	}
}
