package adminapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authflow"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/upstreamerr"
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
	case errors.Is(err, authorizer.ErrOwnedByOther):
		httpx.ErrorS(c, httpx.SubAuthorizerOwnedByOther, "该账号已被其他租户管理，请联系平台")
	default:
		httpx.Fail(c, http.StatusInternalServerError, "授权方归属操作失败", err)
	}
}

func (a *API) platformStateRedirect(c *gin.Context, raw string) (string, bool) {
	ctx := c.Request.Context()
	tid, ok := queryTenantID(c)
	if !ok {
		return "", false
	}
	if tid != nil {
		if _, err := a.d.Tenants.Get(ctx, *tid); err != nil {
			ownershipError(c, err)
			return "", false
		}
	}
	actor := authflow.Identity{TenantID: tid, ActorType: oplog.ActorPlatform, ActorID: adminsession.UserID(c)}
	redirect, err := authflow.StateRedirect(ctx, a.d.MC, raw, actor, nil)
	switch {
	case errors.Is(err, authflow.ErrInvalidRedirect):
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
	case err != nil:
		httpx.Fail(c, http.StatusInternalServerError, "生成授权状态失败", err)
	default:
		return redirect, true
	}
	return "", false
}

func (a *API) platformClaim(c *gin.Context) {
	var body struct {
		State string `json:"state"`
		Code  string `json:"auth_code"`
	}
	if c.ShouldBindJSON(&body) != nil || body.Code == "" {
		httpx.ErrorL(c, http.StatusBadRequest, "请提供 state 和 auth_code")
		return
	}
	ctx := c.Request.Context()
	tid, err := authflow.ConsumePlatformState(ctx, a.d.MC, body.State, adminsession.UserID(c))
	if errors.Is(err, authflow.ErrInvalidState) {
		httpx.ErrorS(c, httpx.SubAuthStateInvalid, err.Error())
		return
	}
	if err != nil {
		// 缓存错误可能包含完整键。保留错误类型便于排障，避免记录一次性 state。
		httpx.Fail(c, http.StatusInternalServerError, "读取授权状态失败", fmt.Errorf("读取授权状态缓存: %T", err))
		return
	}
	app, err := a.d.Registry.Exchange(ctx, body.Code)
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	// 微信已消费授权码，给归属事务独立的提交时限。
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := authflow.ReserveClaim(save, a.d.MC, body.Code); err != nil {
		if errors.Is(err, authflow.ErrInvalidState) {
			httpx.ErrorS(c, httpx.SubAuthStateInvalid, err.Error())
		} else {
			httpx.Fail(c, http.StatusInternalServerError, "记录授权认领失败", err)
		}
		return
	}
	change, err := a.d.Profiles.ClaimOwnershipForPlatform(save, app, tid)
	if err != nil {
		oplog.SetTarget(c, oplog.Target{TenantID: change.Previous, AppID: app})
		oplog.SetDetail(c, map[string]any{"requested_tenant_id": jsonID(tid)})
		ownershipError(c, err)
		return
	}
	auditOwnership(c, app, change)
	httpx.OK(c, gin.H{"appid": app})
}
