// Package innerapi 暴露 /inner 内网接口。
//
// [重要] 本组接口使用历史兼容信封 {code:0, msg, data}，与 /api 的标准信封（code:200）
// 刻意不同：这是下游业务服务的既定契约，code != 0 即按失败处理。不要"顺手统一"。
// 本组当前无鉴权，靠网络隔离，不对公网暴露。
package innerapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authflow"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/component"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/openaccount"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tokenaudit"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

// appIDPattern 校验 appid 的合法格式。appid 直接拼进缓存/锁键
// （wxcp:authz:token:<appid> 与 wxcp:lock:authz:token:<appid>）并作为
// authorizer.TokenService.refresherFor 内部 map 的 key：不校验会让任意笔误
// 在该 map 里永久占位（无淘汰机制），也可能靠特殊字符撞破缓存/锁键的命名空间隔离。
// 微信 appid 本身就是字母数字组合，这里放宽到下划线/短横线留余量。
var appIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

// ComponentTokenProvider 提供服务商令牌。
type ComponentTokenProvider interface {
	Token(ctx context.Context) (string, error)
}

// AuthorizerTokenProvider 提供授权方令牌。
type AuthorizerTokenProvider interface {
	Token(ctx context.Context, appID string) (string, error)
}

// AuthFlowProvider 提供授权链路能力：取预授权码、用授权码换取授权信息并落库。
type AuthFlowProvider interface {
	PreAuthCode(ctx context.Context) (string, error)
	CompleteAuthorization(ctx context.Context, authCode string) (string, error)
}

// AuthorizerProfileProvider 提供授权方账号信息查询。
type AuthorizerProfileProvider interface {
	GetProfile(ctx context.Context, appID string) (*authorizer.Profile, error)
}

// SessionProvider 提供小程序登录 code 换会话信息的能力。
type SessionProvider interface {
	Code2Session(ctx context.Context, authorizerAppID, jsCode string) (*wxopen.SessionResult, error)
}

// Deps 是 innerapi 的依赖。
type Deps struct {
	OpenAccounts interface {
		Capture(context.Context, string) (openaccount.Scope, openaccount.Snapshot, error)
		SaveMP(context.Context, openaccount.Scope, openaccount.Snapshot, string, string) error
	}
	ComponentToken    ComponentTokenProvider
	AuthorizerToken   AuthorizerTokenProvider
	AuthFlow          AuthFlowProvider
	AuthorizerProfile AuthorizerProfileProvider
	Session           SessionProvider
	MPUser            MPUserProvider
	// ComponentAppID 返回服务商 appid，拼授权页链接（BuildAuthURL 的 component_appid 参数）要用。
	// 是函数而非值：它来自 system_config，构造 API 时可能还没初始化。
	ComponentAppID func() string
	// TokenAudit 收两个令牌口的取用留痕。为 nil 时用 tokenaudit.Nop 兜底。
	TokenAudit tokenaudit.Recorder
	Logger     *slog.Logger
}

// API 持有 /inner 组的处理器。
type API struct {
	deps Deps
}

// New 构造 API。
func New(d Deps) *API { return &API{deps: d} }

// Register 把路由挂到给定分组上。
//
// [重要] 审计中间件只挂两条**令牌**路由，不挂整组。其余端点（授权链接、
// code2session、账号信息……）并不签发令牌，给它们记「取用」会让那张表的语义糊掉。
//
// 也注意它挂不到 1005：middleware.RequireInitialized 是组级中间件，未初始化时
// 在路由级中间件之前就短路了。那是刻意的，理由见 tokenaudit.Record.ResultCode。
func (a *API) Register(g *gin.RouterGroup) {
	audit := a.deps.TokenAudit
	if audit == nil {
		audit = tokenaudit.Nop{}
	}

	g.GET("/component-access-token",
		tokenaudit.Middleware(audit, tokenaudit.MiddlewareConfig{
			TokenKind: tokenaudit.TokenComponent,
			// 服务商令牌没有授权方概念，「哪个账号」记服务商自身 appid。
			TargetAppID: tokenaudit.StaticAppID(a.deps.ComponentAppID),
		}),
		a.componentAccessToken)
	g.GET("/authorizer-access-token",
		tokenaudit.Middleware(audit, tokenaudit.MiddlewareConfig{
			TokenKind:   tokenaudit.TokenAuthorizer,
			TargetAppID: tokenaudit.QueryAppID,
		}),
		a.authorizerAccessToken)
	g.GET("/auth-url", a.authURL)
	g.POST("/auth-callback", a.authCallback)
	g.GET("/authorizer", a.authorizerInfo)
	g.POST("/code2session", a.code2Session)
	a.registerMPUser(g)
}

func (a *API) componentAccessToken(c *gin.Context) {
	tok, err := a.deps.ComponentToken.Token(c.Request.Context())
	if err != nil {
		// ticket 没到是运维可见的正常状态，与微信接口故障区分开，便于定位。
		if errors.Is(err, component.ErrTicketNotReady) {
			a.deps.Logger.Warn("inner: component token 请求时 ticket 尚未就绪")
			httpx.InnerFail(c, httpx.InnerCodeTicketNotReady, "component_verify_ticket 尚未就绪")
			return
		}
		// 上游错误原文可能含凭据，只记日志不回传；msg 里只放 wechatFailureMsg
		// 挑出来的、确认不含凭据的那部分。
		a.deps.Logger.Error("inner: 取 component token 失败", "err", err)
		httpx.InnerFail(c, httpx.InnerCodeWechatAPIFailed, wechatFailureMsg(err, "获取 component_access_token 失败"))
		return
	}
	httpx.InnerOK(c, gin.H{"token": tok})
}

func (a *API) authorizerAccessToken(c *gin.Context) {
	appID := c.Query("appid")
	if appID == "" {
		httpx.InnerFail(c, httpx.InnerCodeBadRequest, "缺少 appid 参数")
		return
	}
	if !appIDPattern.MatchString(appID) {
		httpx.InnerFail(c, httpx.InnerCodeBadRequest, "appid 格式不合法")
		return
	}

	tok, err := a.deps.AuthorizerToken.Token(c.Request.Context(), appID)
	if err != nil {
		switch {
		case errors.Is(err, authorizer.ErrNeedReauth):
			a.deps.Logger.Warn("inner: 授权方缺少 refresh_token", "appid", appID)
			httpx.InnerFail(c, httpx.InnerCodeAuthorizerNotFound, "授权方不存在或需重新授权")
		case errors.Is(err, component.ErrTicketNotReady):
			httpx.InnerFail(c, httpx.InnerCodeTicketNotReady, "component_verify_ticket 尚未就绪")
		default:
			a.deps.Logger.Error("inner: 取 authorizer token 失败", "appid", appID, "err", err)
			httpx.InnerFail(c, httpx.InnerCodeWechatAPIFailed, wechatFailureMsg(err, "获取 authorizer_access_token 失败"))
		}
		return
	}
	httpx.InnerOK(c, gin.H{"token": tok})
}

// authURLKindMap 把 query 里的 kind 字面量映射成 authflow.AuthURLKind。
// 在 handler 层用白名单校验（而非直接透传给 BuildAuthURL 让它兜底报错），
// 是为了让非法 kind 在打微信接口之前就短路成 1004，不浪费一次预授权码请求。
var authURLKindMap = map[string]authflow.AuthURLKind{
	"pc":     authflow.KindPC,
	"mobile": authflow.KindMobile,
}

func (a *API) authURL(c *gin.Context) {
	redirectURI := c.Query("redirect_uri")
	if redirectURI == "" {
		httpx.InnerFail(c, httpx.InnerCodeBadRequest, "缺少 redirect_uri 参数")
		return
	}
	authType, convErr := strconv.Atoi(c.Query("auth_type"))
	if convErr != nil || authType < 1 || authType > 3 {
		httpx.InnerFail(c, httpx.InnerCodeBadRequest, "auth_type 须为 1/2/3")
		return
	}
	kind, ok := authURLKindMap[c.Query("kind")]
	if !ok {
		httpx.InnerFail(c, httpx.InnerCodeBadRequest, "kind 须为 pc/mobile")
		return
	}

	ctx := c.Request.Context()
	preAuthCode, err := a.deps.AuthFlow.PreAuthCode(ctx)
	if err != nil {
		// 预授权码依赖服务商令牌，ticket 未就绪与其它微信调用一样区分开单独处理。
		if errors.Is(err, component.ErrTicketNotReady) {
			a.deps.Logger.Warn("inner: auth-url 请求时 ticket 尚未就绪")
			httpx.InnerFail(c, httpx.InnerCodeTicketNotReady, "component_verify_ticket 尚未就绪")
			return
		}
		a.deps.Logger.Error("inner: 取预授权码失败", "err", err)
		httpx.InnerFail(c, httpx.InnerCodeWechatAPIFailed, wechatFailureMsg(err, "获取预授权码失败"))
		return
	}

	authURL, err := authflow.BuildAuthURL(kind, a.deps.ComponentAppID(), preAuthCode, redirectURI, authType)
	if err != nil {
		// 两步（取预授权码 / 拼链接）任一失败都归 1003：此处到达时入参已在上面校验过，
		// 唯一现实诱因是 ComponentAppID 未配置——部署问题而非调用方参数问题。
		a.deps.Logger.Error("inner: 拼授权页链接失败", "err", err)
		httpx.InnerFail(c, httpx.InnerCodeWechatAPIFailed, "拼授权页链接失败")
		return
	}
	httpx.InnerOK(c, gin.H{"url": authURL})
}

func (a *API) authCallback(c *gin.Context) {
	var req struct {
		AuthCode string `json:"auth_code"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.AuthCode == "" {
		httpx.InnerFail(c, httpx.InnerCodeBadRequest, "缺少 auth_code 参数")
		return
	}

	appID, err := a.deps.AuthFlow.CompleteAuthorization(c.Request.Context(), req.AuthCode)
	if err != nil {
		if errors.Is(err, component.ErrTicketNotReady) {
			a.deps.Logger.Warn("inner: auth-callback 请求时 ticket 尚未就绪")
			httpx.InnerFail(c, httpx.InnerCodeTicketNotReady, "component_verify_ticket 尚未就绪")
			return
		}
		// authCode 不打日志：它是一次性凭据，值本身不敏感但与 token 类字段同等对待，
		// 沿用「上游错误原文不回传、只记服务端日志」的既有做法。
		a.deps.Logger.Error("inner: 授权码换取授权信息失败", "err", err)
		httpx.InnerFail(c, httpx.InnerCodeWechatAPIFailed, wechatFailureMsg(err, "授权码换取授权信息失败"))
		return
	}
	httpx.InnerOK(c, gin.H{"appid": appID})
}

func (a *API) authorizerInfo(c *gin.Context) {
	appID := c.Query("appid")
	if appID == "" {
		httpx.InnerFail(c, httpx.InnerCodeBadRequest, "缺少 appid 参数")
		return
	}
	if !appIDPattern.MatchString(appID) {
		httpx.InnerFail(c, httpx.InnerCodeBadRequest, "appid 格式不合法")
		return
	}

	profile, err := a.deps.AuthorizerProfile.GetProfile(c.Request.Context(), appID)
	if err != nil {
		switch {
		case errors.Is(err, authorizer.ErrNotFound), errors.Is(err, authorizer.ErrNeedReauth):
			a.deps.Logger.Warn("inner: 授权方不存在或需重新授权", "appid", appID)
			httpx.InnerFail(c, httpx.InnerCodeAuthorizerNotFound, "授权方不存在或需重新授权")
		default:
			a.deps.Logger.Error("inner: 取授权方账号信息失败", "appid", appID, "err", err)
			httpx.InnerFail(c, httpx.InnerCodeWechatAPIFailed, wechatFailureMsg(err, "获取授权方账号信息失败"))
		}
		return
	}

	// [重要] 这是账号信息接口，绝不能带出任何 token：逐字段显式构造响应体，
	// 不直接序列化 *authorizer.Profile。将来给 Profile 加 token 类字段，
	// 这里不会自动多出新字段——必须显式加一行才会泄露，把决定权留在这一处。
	httpx.InnerOK(c, gin.H{
		"appid":           profile.AppID,
		"account_type":    profile.AccountType,
		"nick_name":       profile.NickName,
		"head_img":        profile.HeadImg,
		"user_name":       profile.UserName,
		"alias":           profile.Alias,
		"principal_name":  profile.PrincipalName,
		"service_type":    profile.ServiceType,
		"verify_type":     profile.VerifyType,
		"func_ids":        profile.FuncIDs,
		"auth_status":     profile.AuthStatus,
		"authorized_at":   profile.AuthorizedAt,
		"unauthorized_at": profile.UnauthorizedAt,
		"created_at":      profile.CreatedAt,
		"updated_at":      profile.UpdatedAt,
	})
}

func (a *API) code2Session(c *gin.Context) {
	var req struct {
		AppID  string `json:"appid"`
		JsCode string `json:"js_code"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.AppID == "" || req.JsCode == "" {
		httpx.InnerFail(c, httpx.InnerCodeBadRequest, "缺少 appid 或 js_code 参数")
		return
	}
	if !appIDPattern.MatchString(req.AppID) {
		httpx.InnerFail(c, httpx.InnerCodeBadRequest, "appid 格式不合法")
		return
	}

	ctx := c.Request.Context()
	var sc openaccount.Scope
	var snap openaccount.Snapshot
	var captureErr error
	if a.deps.OpenAccounts != nil {
		read, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		sc, snap, captureErr = a.deps.OpenAccounts.Capture(read, req.AppID)
		cancel()
	}
	result, err := a.deps.Session.Code2Session(ctx, req.AppID, req.JsCode)
	if err != nil {
		if errors.Is(err, component.ErrTicketNotReady) {
			a.deps.Logger.Warn("inner: code2session 请求时 ticket 尚未就绪", "appid", req.AppID)
			httpx.InnerFail(c, httpx.InnerCodeTicketNotReady, "component_verify_ticket 尚未就绪")
			return
		}
		// js_code 与 session_key 都不打日志：js_code 是一次性登录凭据，session_key
		// 是能解密用户数据的敏感值；appid 可以记，是定位"哪个授权方在报错"的唯一信号。
		a.deps.Logger.Error("inner: code2session 失败", "appid", req.AppID)
		httpx.InnerFail(c, httpx.InnerCodeWechatAPIFailed, wechatFailureMsg(err, "code2session 失败"))
		return
	}

	if a.deps.OpenAccounts != nil {
		reason := ""
		switch {
		case errors.Is(captureErr, openaccount.ErrChanged):
			reason = "unavailable"
		case captureErr != nil:
			reason = "read_failed"
		case snap.State != "bound":
			reason = snap.State
		case strings.TrimSpace(result.OpenID) == "" || strings.TrimSpace(result.UnionID) == "":
			reason = "empty"
		default:
			write, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
			err = a.deps.OpenAccounts.SaveMP(write, sc, snap, result.OpenID, result.UnionID)
			cancel()
			switch {
			case errors.Is(err, openaccount.ErrChanged):
				reason = "changed"
			case errors.Is(err, openaccount.ErrConflict):
				reason = "conflict"
			case err != nil:
				reason = "write_failed"
			}
		}
		if reason != "" {
			a.deps.Logger.Info("inner: 跳过小程序身份采集", "reason", reason, "count", 1)
		}
	}
	// session_key 是该接口的正当返回值（调用方要用它解密用户数据），可以回传，
	// 但绝不能进日志——上面的成功路径也刻意不打它。
	httpx.InnerOK(c, gin.H{
		"openid":      result.OpenID,
		"unionid":     result.UnionID,
		"session_key": result.SessionKey,
	})
}

// wechatFailureMsg 把微信 APIError 的 errcode/errmsg 转成下游能看到的 msg——
// 这是下游运维定位"哪种微信故障"的唯一信号（设计 §10：1003 的 msg 须带微信
// errcode/errmsg）。wxopen.APIError.Error() 只含 errcode+errmsg，不含任何凭据，
// 可安全外传；非 APIError（如网络错误、内部 wrap 出来的错误）原文可能带内部细节
// 甚至凭据（C1 修复前的教训），一律回退到固定文案，不把内部错误原文外传。
func wechatFailureMsg(err error, fallback string) string {
	var apiErr *wxopen.APIError
	if errors.As(err, &apiErr) {
		return fmt.Sprintf("微信接口失败: errcode=%d errmsg=%s", apiErr.ErrCode, apiErr.ErrMsg)
	}
	return fallback
}
