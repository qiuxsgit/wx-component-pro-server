package userapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authflow"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/upstreamerr"
)

type AuthorizationFlow interface {
	PreAuthCodeExpiry(context.Context) (string, int, error)
	PreAuthCode(context.Context) (string, error)
	ComponentAppID() string
	Exchange(context.Context, string) (string, error)
	SyncAuthorizedProfile(context.Context, string) error
}

type ClaimStore interface {
	ClaimOwnership(context.Context, string, *int64) (authorizer.OwnershipChange, error)
	UnbindOwnership(context.Context, string, int64) (authorizer.OwnershipChange, error)
}

func authorizationActor(c *gin.Context) authflow.Identity {
	return authflow.Identity{TenantID: &currentMembership(c).Tenant.ID, ActorType: oplog.ActorTenant, ActorID: currentUser(c).ID}
}

func (a *API) authURL(c *gin.Context) {
	q, err := url.ParseQuery(c.Request.URL.RawQuery)
	if err != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "授权链接查询参数无效")
		return
	}
	kind := authflow.KindPC
	if q.Has("kind") {
		kind = authflow.AuthURLKind(q.Get("kind"))
	}
	if kind != authflow.KindPC && kind != authflow.KindMobile {
		httpx.ErrorL(c, http.StatusBadRequest, "kind 须为 pc 或 mobile")
		return
	}
	authType := 3
	if q.Has("auth_type") {
		authType, err = strconv.Atoi(q.Get("auth_type"))
		if err != nil || authType < 1 || authType > 3 {
			httpx.ErrorL(c, http.StatusBadRequest, "auth_type 须为 1/2/3")
			return
		}
	}
	ctx := c.Request.Context()
	hosts, err := a.deps.RedirectHosts(ctx)
	if err != nil {
		fail(c, err)
		return
	}
	redirect, err := authflow.StateRedirect(ctx, a.deps.Cache, q.Get("redirect_uri"), authorizationActor(c), hosts)
	if err != nil {
		fail(c, err)
		return
	}
	code, err := a.deps.AuthFlow.PreAuthCode(ctx)
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	link, err := authflow.BuildAuthURL(kind, a.deps.AuthFlow.ComponentAppID(), code, redirect, authType)
	if err != nil {
		fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"url": link, "kind": kind, "auth_type": authType})
}

func (a *API) claimAuthorizer(c *gin.Context) {
	var body struct {
		State string `json:"state"`
		Code  string `json:"auth_code"`
	}
	if !bind(c, &body) {
		return
	}
	if body.Code == "" {
		httpx.ErrorL(c, http.StatusBadRequest, "auth_code 必填")
		return
	}
	ctx := c.Request.Context()
	actor := authorizationActor(c)
	if err := authflow.ConsumeState(ctx, a.deps.Cache, body.State, actor); err != nil {
		fail(c, err)
		return
	}
	app, err := a.deps.AuthFlow.Exchange(ctx, body.Code)
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	oplog.SetTarget(c, oplog.Target{TenantID: actor.TenantID, AppID: app})
	// 微信已消费授权码，给归属事务独立的提交时限。
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := authflow.ReserveClaim(save, a.deps.Cache, body.Code); err != nil {
		fail(c, err)
		return
	}
	if _, err := a.deps.Claims.ClaimOwnership(save, app, actor.TenantID); err != nil {
		fail(c, err)
		return
	}
	a.refreshClaim(save, *actor.TenantID, app)
	httpx.OK(c, gin.H{"appid": app})
}

func (a *API) syncAuthorizerProfile(c *gin.Context) {
	err := a.deps.AuthFlow.SyncAuthorizedProfile(c.Request.Context(), c.Param("appid"))
	if errors.Is(err, authorizer.ErrNeedReauth) {
		httpx.ErrorS(c, httpx.SubNeedReauth, "此账号的微信授权已失效，请重新授权。")
		return
	}
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	httpx.NoData(c)
}

func (a *API) unbindAuthorizer(c *gin.Context) {
	tid, app := tenantID(c), c.Param("appid")
	change, err := a.deps.Claims.UnbindOwnership(c.Request.Context(), app, tid)
	// 只有已核验归属的移除请求可见办理提示，跨空间认领不透露原空间进度。
	if errors.Is(err, authorizer.ErrFilingActive) {
		httpx.ErrorL(c, http.StatusConflict, "该账号有未结束的认证或备案，暂不能移除。请前往「认证与备案」查看进度")
		return
	}
	if err != nil {
		fail(c, err)
		return
	}
	oplog.SetTarget(c, oplog.Target{TenantID: change.Previous, AppID: app})
	httpx.NoData(c)
}
