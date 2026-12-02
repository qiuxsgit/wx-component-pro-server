package innerapi

import (
	"context"
	"errors"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/component"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

// MPUserProvider 是代小程序取用户敏感信息的能力。
//
// [边界] 本服务只做通道：把微信返回的东西原样交给下游业务服务，
// **不建用户、不发会话、不落库**。这与 code2session 是同一条边界。
type MPUserProvider interface {
	GetUserPhoneNumber(ctx context.Context, appID, code string) (*wxopen.PhoneInfo, error)
	GetUserEncryptKey(ctx context.Context, appID, openID, signature, sigMethod string) ([]wxopen.UserEncryptKey, error)
}

// registerMPUser 挂两个代小程序的用户信息端点。
//
// 它们放在 /inner 而不是 /api/admin/v1，是因为调用方是**下游业务服务**而不是人：
// 管理端界面上没有任何一处需要看某个用户的手机号。
func (a *API) registerMPUser(g *gin.RouterGroup) {
	g.POST("/mp/user-phone", a.userPhoneNumber)
	g.POST("/mp/user-encrypt-key", a.userEncryptKey)
}

// mpUserFail 与 code2session 的错误分流一致：ticket 未就绪单列，其余归微信接口失败。
func (a *API) mpUserFail(c *gin.Context, appID string, err error, what string) {
	if errors.Is(err, component.ErrTicketNotReady) {
		a.deps.Logger.Warn("inner: "+what+" 时 ticket 尚未就绪", "appid", appID)
		httpx.InnerFail(c, httpx.InnerCodeTicketNotReady, "component_verify_ticket 尚未就绪")
		return
	}
	// code / signature 都不打日志：前者是一次性凭据，后者是会话密钥的派生值。
	a.deps.Logger.Error("inner: "+what+" 失败", "appid", appID, "err", err)
	httpx.InnerFail(c, httpx.InnerCodeWechatAPIFailed, wechatFailureMsg(err, what+" 失败"))
}

func (a *API) userPhoneNumber(c *gin.Context) {
	var req struct {
		AppID string `json:"appid"`
		Code  string `json:"code"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.AppID == "" || req.Code == "" {
		httpx.InnerFail(c, httpx.InnerCodeBadRequest, "缺少 appid 或 code 参数")
		return
	}
	if !appIDPattern.MatchString(req.AppID) {
		httpx.InnerFail(c, httpx.InnerCodeBadRequest, "appid 格式不合法")
		return
	}

	info, err := a.deps.MPUser.GetUserPhoneNumber(c.Request.Context(), req.AppID, req.Code)
	if err != nil {
		a.mpUserFail(c, req.AppID, err, "获取用户手机号")
		return
	}

	// 手机号是本接口的正当返回值（下游业务要用），但**绝不进日志**。
	httpx.InnerOK(c, gin.H{
		"phone_number":      info.PhoneNumber,
		"pure_phone_number": info.PurePhoneNumber,
		"country_code":      info.CountryCode,
		"watermark": gin.H{
			"timestamp": info.Watermark.Timestamp,
			"appid":     info.Watermark.AppID,
		},
	})
}

func (a *API) userEncryptKey(c *gin.Context) {
	var req struct {
		AppID     string `json:"appid"`
		OpenID    string `json:"openid"`
		Signature string `json:"signature"`
		SigMethod string `json:"sig_method"`
	}
	if err := c.ShouldBindJSON(&req); err != nil ||
		req.AppID == "" || req.OpenID == "" || req.Signature == "" {
		httpx.InnerFail(c, httpx.InnerCodeBadRequest, "缺少 appid / openid / signature 参数")
		return
	}
	if !appIDPattern.MatchString(req.AppID) {
		httpx.InnerFail(c, httpx.InnerCodeBadRequest, "appid 格式不合法")
		return
	}
	if req.SigMethod == "" {
		// 微信目前只支持这一种，缺省补上省得每个调用方都记一遍。
		req.SigMethod = "hmac_sha256"
	}

	keys, err := a.deps.MPUser.GetUserEncryptKey(
		c.Request.Context(), req.AppID, req.OpenID, req.Signature, req.SigMethod)
	if err != nil {
		a.mpUserFail(c, req.AppID, err, "获取用户加密密钥")
		return
	}

	items := make([]gin.H, 0, len(keys))
	for _, k := range keys {
		items = append(items, gin.H{
			"encrypt_key": k.EncryptKey,
			"version":     k.Version,
			"expire_in":   k.ExpireIn,
			"iv":          k.IV,
		})
	}
	httpx.InnerOK(c, gin.H{"key_info_list": items})
}
