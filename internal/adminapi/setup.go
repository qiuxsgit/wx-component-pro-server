package adminapi

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/config"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/setup"
)

// gone 是「已初始化后 setup 组整体消失」的统一响应。
func gone(c *gin.Context) {
	httpx.ErrorL(c, http.StatusNotFound, "系统已初始化")
	c.Abort()
}

// setupStatus 是 setup 组里唯一一个**已初始化后仍要能回话**的端点：
// 前端靠它决定「跳 /setup 还是跳登录页」，回 404 会让前端无从判断。
func (a *API) setupStatus(c *gin.Context) {
	httpx.OK(c, gin.H{"initialized": a.d.Setup.Initialized(c.Request.Context())})
}

func (a *API) setupUnlock(c *gin.Context) {
	ctx := c.Request.Context()
	if a.d.Setup.Initialized(ctx) {
		gone(c)
		return
	}

	var req struct {
		Token string `json:"token"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.Token == "" {
		httpx.ErrorL(c, http.StatusBadRequest, "缺少 token 参数")
		return
	}

	if err := a.d.Setup.Unlock(ctx, req.Token); err != nil {
		switch {
		case errors.Is(err, setup.ErrAlreadyInitialized):
			gone(c)
		case errors.Is(err, setup.ErrBadSetupToken):
			// 不打入参 token：这是登录类失败，值不该进日志。
			httpx.ErrorL(c, http.StatusUnauthorized, "初始 token 不正确")
		default:
			httpx.Fail(c, http.StatusInternalServerError, "校验初始 token 失败", err)
		}
		return
	}

	id, err := a.d.SetupSession.Create(ctx, "setup")
	if err != nil {
		httpx.Fail(c, http.StatusInternalServerError, "创建初始化会话失败", err)
		return
	}
	a.d.SetupSession.SetCookie(c, adminsession.CookieSetup, id)
	httpx.OK(c, gin.H{"unlocked": true})
}

func (a *API) setupComplete(c *gin.Context) {
	ctx := c.Request.Context()
	if a.d.Setup.Initialized(ctx) {
		gone(c)
		return
	}

	// [重要] 必须校验 setup 会话。只验 token 不验会话，等于让 complete
	// 变成一个可被任意来源直接调用的初始化接口。
	sid, err := c.Cookie(adminsession.CookieSetup)
	if err != nil {
		httpx.ErrorL(c, http.StatusUnauthorized, "请先用初始 token 解锁")
		return
	}
	if _, err := a.d.SetupSession.Resolve(ctx, sid); err != nil {
		httpx.ErrorL(c, http.StatusUnauthorized, "初始化会话已过期，请重新解锁")
		return
	}

	var req struct {
		Username             string `json:"username"`
		Password             string `json:"password"`
		ComponentAppID       string `json:"component_appid"`
		AppSecret            string `json:"app_secret"`
		Token                string `json:"token"`
		EncodingAESKey       string `json:"encoding_aes_key"`
		WeChatCallbackOrigin string `json:"wechat_callback_origin"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "请求体格式错误")
		return
	}
	for name, v := range map[string]string{
		"username": req.Username, "password": req.Password,
		"component_appid": req.ComponentAppID, "app_secret": req.AppSecret,
		"token": req.Token, "encoding_aes_key": req.EncodingAESKey,
	} {
		if v == "" {
			httpx.ErrorL(c, http.StatusBadRequest, "缺少参数 "+name)
			return
		}
	}

	origin, err := platformsetting.NormalizeWeChatCallbackOrigin(req.WeChatCallbackOrigin)
	if err != nil {
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
		return
	}
	err = a.d.Setup.Complete(ctx, setup.CompleteInput{
		WeChatCallbackOrigin: origin,
		Username:             req.Username,
		Password:             req.Password,
		Cred: config.ComponentConfig{
			AppID:          req.ComponentAppID,
			AppSecret:      req.AppSecret,
			Token:          req.Token,
			EncodingAESKey: req.EncodingAESKey,
		},
	})
	switch {
	case err == nil:
	case errors.Is(err, setup.ErrAlreadyInitialized):
		gone(c)
		return
	case errors.Is(err, adminuser.ErrOwnerRequired):
		httpx.ErrorL(c, http.StatusBadRequest, adminuser.ErrOwnerRequired.Error())
		return
	case errors.Is(err, adminuser.ErrPasswordTooShort), errors.Is(err, adminuser.ErrPasswordTooLong):
		// 两条都必须显式分流成 400 并把文案指向密码本身。落进下面的 default
		// 会变成 500「请检查服务商凭据是否正确」，把人指到完全无关的地方。
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
		return
	default:
		// err 可能含 EncodingAESKey 长度之类的细节，但绝不含密钥本身
		// （wxcrypto.New 的错误只讲长度）。仍走 Fail 记录服务端日志，
		// 对外只给固定文案。
		httpx.Fail(c, http.StatusInternalServerError, "初始化失败，请检查服务商凭据是否正确", err)
		return
	}

	// 初始化完成，setup 会话立刻作废。
	if err := a.d.SetupSession.Destroy(ctx, sid); err != nil {
		a.d.Logger.Error("adminapi: 销毁初始化会话失败", "err", err)
	}
	a.d.SetupSession.ClearCookie(c, adminsession.CookieSetup)

	httpx.OK(c, gin.H{"initialized": true})
}
