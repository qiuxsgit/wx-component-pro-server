package userapi

import (
	"context"
	"errors"
	"html"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpregistration"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
)

type RegistrationService = adminapi.RegistrationService

func (a *API) registerMiniProgramRegistration(public, g *gin.RouterGroup) {
	const prefix = adminapi.RegistrationBase
	const perm = tenantperm.MPRegistrationManage
	h := adminapi.RegistrationHTTP{Service: a.deps.Registration, Bridge: a.deps.RegistrationBridge, Actor: registrationActor, Recheck: a.recheckRegistration}
	a.reg(g, "GET", adminapi.RegistrationSources, perm, "", h.Sources)
	a.reg(g, "GET", prefix, perm, "", h.List)
	a.reg(g, "GET", prefix+"/latest", perm, "", h.Latest)
	a.reg(g, "GET", prefix+"/:attempt_id", perm, "", h.Get)
	a.reg(g, "POST", prefix+"/:attempt_id/confirm", perm, "mp.registration.confirm", h.Confirm)
	write := func(path, action string, handler gin.HandlerFunc) {
		a.reg(g, "POST", prefix+path, perm, "mp.registration."+action, func(c *gin.Context) {
			if c.GetHeader("X-Workspace-Request") != "1" {
				httpx.ErrorL(c, 400, "请从微信工作台办理注册")
				return
			}
			handler(c)
		})
	}
	write("", "start", h.Start)
	write("/:attempt_id/cancel", "cancel", h.Cancel)
	write("/:attempt_id/refresh", "refresh", h.Refresh)
	write("/:attempt_id/resume", "resume", h.Resume)
	a.reg(public, "GET", strings.TrimPrefix(mpregistration.LaunchPath, "/api/v1"), PermCustom, "", a.registrationLaunch)
	a.reg(public, "GET", strings.TrimPrefix(mpregistration.ReturnPath, "/api/v1"), PermCustom, "", a.registrationReturn)
}

func registrationActor(c *gin.Context) mpregistration.Actor {
	return mpregistration.Actor{TenantID: currentMembership(c).Tenant.ID, AccountID: currentUser(c).ID, SessionVersion: currentUser(c).SessionVersion}
}

func (a *API) recheckRegistration(ctx context.Context, c *gin.Context, actor mpregistration.Actor) error {
	user, err := a.deps.Accounts.GetByID(ctx, actor.AccountID)
	if err != nil {
		return err
	}
	if user.Status != account.StatusActive || user.SessionVersion != actor.SessionVersion {
		return usersession.ErrNoSession
	}
	request := c.Request
	c.Request = request.WithContext(ctx)
	defer func() { c.Request = request }()
	err = a.authorizeTenant(c, actor.TenantID, actor.AccountID, tenantperm.MPRegistrationManage, false)
	if errors.Is(err, errTenantDisabled) {
		return tenant.ErrDisabled
	}
	return err
}

// Use a real console document as the WeChat entry page. A redirect from the
// admin client would carry the admin origin instead of the registered origin.
func (a *API) registrationLaunch(c *gin.Context) {
	c.Header("Referrer-Policy", "strict-origin")
	c.Header("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	target, err := a.deps.RegistrationBridge.Launch(c.Request.Context(), c.Query("state"))
	if err != nil {
		c.String(200, "确认链接已失效，请返回原窗口查看注册进度。")
		return
	}
	link := html.EscapeString(target)
	c.Data(200, "text/html; charset=utf-8", []byte(`<!doctype html><html lang="zh-CN"><meta charset="utf-8"><title>微信确认</title><meta http-equiv="refresh" content="0;url=`+link+`"><p>正在前往微信确认页。<a href="`+link+`">继续</a></p></html>`))
}

func (a *API) registrationReturn(c *gin.Context) {
	c.Header("Referrer-Policy", "no-referrer")
	if c.Query("state") != "" || c.Query("ticket") != "" {
		// Persist the receipt even when the confirmation tab closes immediately.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 5*time.Second)
		defer cancel()
		outcome := "failed"
		if err := a.deps.RegistrationBridge.Receive(ctx, c.Query("state"), c.Query("ticket")); err == nil {
			outcome = "received"
		}
		c.Redirect(http.StatusSeeOther, mpregistration.ReturnPath+"?result="+outcome)
		return
	}
	if c.Query("result") == "received" {
		c.String(200, "已收到微信确认，请返回发起注册的窗口继续办理。")
		return
	}
	c.String(200, "未收到有效的微信确认，请返回原窗口查看注册进度。")
}
