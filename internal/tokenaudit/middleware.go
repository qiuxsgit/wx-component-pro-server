package tokenaudit

import (
	"strings"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
)

// CallerHeader 是下游用来自报家门的可选请求头。
//
// [重要] 它是**可选**的。/inner 的信封契约不可改（Java 老服务已在解析），
// 但加一个可选头是纯加法：老服务不改也照常工作，只是审计里显示 unknown，
// 之后再推动它带上。
const CallerHeader = "X-Caller"

// ResultCodeUnknown 表示这次请求没有走信封函数就结束了——现实中只可能是 handler panic
// （由全局 Recovery 兜住）。记 0 会谎报成功，所以用一个明确的哨兵值。
const ResultCodeUnknown = -1

// MiddlewareConfig 是审计中间件的每路由配置。
type MiddlewareConfig struct {
	// TokenKind 是这条路由签发的令牌类型。
	TokenKind TokenKind
	// TargetAppID 返回这次请求的令牌归属账号：
	// 授权方口读 query，服务商口回服务商自身 appid。
	TargetAppID func(c *gin.Context) string
}

// Middleware 采集 /inner 令牌口的取用记录。只挂在两条令牌路由上，不挂整组。
//
// [重要] 记录写在 defer 里，与 middleware.AccessLog 同理：handler panic 时
// c.Next() 之后的代码不会执行，不放 defer 就会在最该留痕的那条路径上丢记录。
func Middleware(rec Recorder, cfg MiddlewareConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			code, reason := innerResult(c)
			rec.Record(Record{
				Caller:      callerFrom(c),
				CallerKind:  CallerDownstream,
				ClientIP:    c.ClientIP(),
				UserAgent:   c.Request.UserAgent(),
				TokenKind:   cfg.TokenKind,
				TargetAppID: cfg.TargetAppID(c),
				Action:      ActionIssue,
				ResultCode:  code,
				FailReason:  reason,
				RequestID:   httpx.RequestID(c),
			})
		}()
		c.Next()
	}
}

// innerResult 从 gin.Context 取本次请求的信封码与 msg，由 httpx.InnerOK/InnerFail 埋入。
func innerResult(c *gin.Context) (int, string) {
	v, ok := c.Get(httpx.InnerCodeKey)
	if !ok {
		return ResultCodeUnknown, "未走信封函数即结束（handler panic）"
	}
	code, ok := v.(int)
	if !ok {
		return ResultCodeUnknown, "信封码类型异常"
	}
	if code == httpx.InnerCodeOK {
		return code, ""
	}
	msg, _ := c.Get(httpx.InnerMsgKey)
	reason, _ := msg.(string)
	return code, reason
}

// callerFrom 读 X-Caller 头，没有或不合法则回 CallerUnknown。
//
// [重要] 这个值完全由调用方控制，且会进数据库、进日志、进管理端页面。
// 因此**只保留 [A-Za-z0-9._-]**，其余字符一律丢弃：
//   - 换行会把一行日志拆成两行，伪造出一条不存在的日志记录；
//   - 控制字符与不可见字符会让管理端列表显示错乱。
//
// 服务名本就长这样（fast-wx-cms），这个字符集不会误伤真实调用方。
// 长度在这里就切到列宽，不留给仓储层——越早收窄越不容易漏。
func callerFrom(c *gin.Context) string {
	raw := c.GetHeader(CallerHeader)
	if raw == "" {
		return CallerUnknown
	}

	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '.', r == '_', r == '-':
			b.WriteRune(r)
		}
		if b.Len() >= maxCaller {
			break
		}
	}
	if b.Len() == 0 {
		return CallerUnknown
	}
	return b.String()
}

// QueryAppID 是授权方令牌口的 TargetAppID 取法：读 ?appid=。
func QueryAppID(c *gin.Context) string { return c.Query("appid") }

// StaticAppID 是服务商令牌口的 TargetAppID 取法：回服务商自身 appid。
// 收函数而非值，因为服务商 appid 来自 system_config，构造路由时可能还没初始化。
func StaticAppID(fn func() string) func(*gin.Context) string {
	return func(*gin.Context) string {
		if fn == nil {
			return ""
		}
		return fn()
	}
}
