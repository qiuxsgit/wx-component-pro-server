package adminapi

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/upstreamerr"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func domainError(c *gin.Context, err error) {
	var api *wxopen.APIError
	switch {
	case errors.Is(err, mpdev.ErrDomainInvalid):
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
	case errors.Is(err, mpdev.ErrDomainBusy), errors.Is(err, mpdev.ErrDomainConflict):
		httpx.ErrorL(c, http.StatusConflict, err.Error())
	case errors.Is(err, mpdev.ErrDomainUnknown):
		httpx.ErrorL(c, http.StatusBadGateway, err.Error())
	case errors.As(err, &api):
		upstreamerr.MPFail(c, api)
	default:
		httpx.ErrorL(c, http.StatusBadGateway, "服务商域名请求失败，请稍后刷新")
	}
}

func (a *API) platformDomains(c *gin.Context) {
	kind := c.Param("kind")
	if kind != "server" && kind != "business" {
		domainError(c, mpdev.ErrDomainInvalid)
		return
	}
	var in mpdev.ComponentDomainChange
	if c.Request.Method == http.MethodGet {
		in.Action = "get"
	} else {
		if c.ShouldBindJSON(&in) != nil || !mpdev.ValidDomainAction(in.Action) || in.Action == "get" || in.IncludePublished == nil {
			domainError(c, mpdev.ErrDomainInvalid)
			return
		}
		oplog.SetDetail(c, map[string]any{"kind": kind, "action": in.Action, "include_published": *in.IncludePublished, "count": len(in.Domains)})
	}
	ctx := c.Request.Context()
	svc, err := a.d.Registry.MPDev(ctx)
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	out, err := svc.ComponentDomains(ctx, kind, in)
	if err != nil {
		domainError(c, err)
		return
	}
	httpx.OK(c, out)
}

func (a *API) platformDomainFile(c *gin.Context) {
	ctx := c.Request.Context()
	svc, err := a.d.Registry.MPDev(ctx)
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	file, err := svc.DomainConfirmFile(ctx)
	if err != nil {
		domainError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	httpx.OK(c, file)
}

func (a *API) publishPlatformDomains(c *gin.Context) {
	var in mpdev.PublishInput
	if c.ShouldBindJSON(&in) != nil {
		domainError(c, mpdev.ErrDomainInvalid)
		return
	}
	ctx := c.Request.Context()
	svc, err := a.d.Registry.MPDev(ctx)
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	out, err := svc.PublishComponentDomains(ctx, in)
	if err != nil {
		domainError(c, err)
		return
	}
	oplog.SetDetail(c, map[string]any{"server": out.Server.Status, "business": out.Business.Status})
	for _, status := range []string{out.Server.Status, out.Business.Status} {
		if status == "failed" {
			oplog.SetFailure(c, httpx.SubWechatAPIError)
			break
		}
		if status == "unknown" {
			oplog.SetFailure(c, http.StatusBadGateway*100)
			break
		}
	}
	httpx.OK(c, out)
}
