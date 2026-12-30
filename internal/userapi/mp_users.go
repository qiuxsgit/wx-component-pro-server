package userapi

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/accesskey"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/openaccount"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
	"github.com/gin-gonic/gin"
)

func (a *API) exchangeLoginCode(c *gin.Context) {
	sig, err := accesskey.Parse(c.Request.Header, time.Now())
	if err != nil {
		httpx.ErrorL(c, 401, "请提供有效的签名和时间戳")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 4096))
	app, code, ok := parseIntegrationPair(body, "js_code")
	if err != nil || !ok || strings.TrimSpace(code) == "" || c.Request.URL.RawQuery != "" {
		httpx.ErrorL(c, 400, "请仅在 JSON 正文中提供有效的 appid 和 js_code")
		return
	}
	ctx := c.Request.Context()
	id, tid, enc, err := a.deps.AccessKeys.CheckCode2SessionKey(ctx, sig.Key, app)
	if err != nil {
		fail(c, err)
		return
	}
	if !a.verifyAccessKey(c, sig, body, enc) {
		return
	}
	sc, snap, err := a.deps.MPLogin.Capture(ctx, app)
	if err != nil {
		unionIDError(c, err)
		return
	}
	if sc.TenantID != tid || sc.AppID != app {
		fail(c, tenant.ErrForbidden)
		return
	}
	result, err := a.deps.Code2Session(ctx, app, code)
	if err != nil || result == nil || strings.TrimSpace(result.OpenID) == "" || strings.TrimSpace(result.SessionKey) == "" {
		loginExchangeError(c, err)
		return
	}
	// 微信换码与本地统计写入期间，都可能发生移交或吊销。
	recheck := func() bool {
		current, _, err := a.deps.MPLogin.Capture(ctx, app)
		if err != nil {
			unionIDError(c, err)
			return false
		}
		if sc != current {
			httpx.ErrorL(c, 409, "小程序归属已变化，请重新登录")
			return false
		}
		currentID, currentTenant, _, err := a.deps.AccessKeys.CheckCode2SessionKey(ctx, sig.Key, app)
		if err != nil {
			fail(c, err)
			return false
		}
		if id != currentID || tid != currentTenant {
			fail(c, tenant.ErrForbidden)
			return false
		}
		return true
	}
	if !recheck() {
		return
	}
	openaccount.CollectMPLogin(ctx, a.deps.MPLogin, sc, snap, result, a.deps.Logger)
	if !recheck() {
		return
	}
	httpx.OK(c, result)
}

func loginExchangeError(c *gin.Context, err error) {
	var api *wxopen.APIError
	if errors.As(err, &api) {
		switch api.ErrCode {
		case 40029, 40163:
			httpx.ErrorL(c, 400, "登录码无效或已使用，请重新登录")
			return
		case 45011:
			httpx.ErrorL(c, 429, "微信登录请求过于频繁，请稍后重试")
			return
		case 61003, 48001:
			httpx.ErrorL(c, 403, "请检查小程序的微信授权")
			return
		}
	}
	httpx.ErrorL(c, 502, "微信换码失败，请获取新的登录码后重试")
}

func (a *API) listMPUsers(c *gin.Context) {
	in := struct {
		Page   int    `json:"page"`
		Size   int    `json:"page_size"`
		OpenID string `json:"openid"`
	}{Page: 1, Size: 20}
	if c.ShouldBindJSON(&in) != nil || in.Page < 1 || in.Page > 1<<31-1 || in.Size < 1 || in.Size > 100 || in.OpenID != "" && !unionOpenID.MatchString(in.OpenID) {
		httpx.ErrorL(c, 400, "请检查分页参数和 OpenID")
		return
	}
	ctx := c.Request.Context()
	sc, _, err := a.deps.MPLogin.Capture(ctx, c.Param("appid"))
	if err != nil {
		unionIDError(c, err)
		return
	}
	if sc.TenantID != tenantID(c) {
		fail(c, tenant.ErrForbidden)
		return
	}
	result, err := a.deps.OpenGroups.ListMPUsers(ctx, sc, in.OpenID, in.Page, in.Size)
	if err != nil {
		unionIDError(c, err)
		return
	}
	httpx.OK(c, result)
}
