// Package router 负责把依赖装配成 HTTP 路由表。
package router

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/innerapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/middleware"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/opsapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/userapi"
)

// RuntimeRegistry 是路由装配真正用得到的那几件能力，由 bootstrap.Registry 实现。
//
// [重要] 收成接口而非 *bootstrap.Registry，是为了让装配接线本身可测：
// bootstrap.New 建的仓储持有 *sql.DB，单测里一调就 panic，于是 router_test
// 只能传全 nil 依赖验 /health —— 「就绪门有没有真的挂在 /inner 上」「/wx 两条路由
// 有没有真的注册」「resolver 是不是 Registry.Pipeline」全都没有用例证明。
// *bootstrap.Registry 天然满足本接口，所以 cmd/server/main.go 一行不用改。
type RuntimeRegistry interface {
	// InitializedChecker 提供 /inner 就绪门要的 Initialized / Ready。
	middleware.InitializedChecker

	// Pipeline 返回当前回调管线；未初始化时返回 nil，/wx 的 handler 据此降级。
	Pipeline() *callback.Pipeline
}

type PublicSiteReader interface {
	PublicSite(context.Context) (platformsetting.PublicSite, error)
	PublicCases(context.Context) ([]platformsetting.PublicCase, error)
}

// Deps 是路由装配所需的全部依赖，由 main 构造后注入。
// 禁止在包级持有这些对象。
type Deps struct {
	Logger *slog.Logger

	// Registry 为空时不注册 /wx（便于单测只验 /health）。
	Registry RuntimeRegistry

	// Inner 为空时不注册 /inner。
	Inner *innerapi.API

	// Admin 为空时不注册 /api/admin/v1。
	Admin *adminapi.API

	// User 为空时不注册 /api/v1。
	User *userapi.API

	PublicSite    PublicSiteReader
	ToAPIsWebhook http.Handler
	ProjectMCP    http.Handler
	MCP           http.Handler

	// Ops 为空时不注册 /ops。
	//
	// [重要] main 只在 OPS_TOKEN 配了值时才构造它。「没配密钥 → 路由压根不存在」
	// 比「没配就放行」安全，也比「没配就 500」诚实：扫不到的端点才是真的没有。
	Ops *opsapi.API
}

// New 构造 HTTP 路由。中间件顺序固定：RequestID → Recovery → AccessLog。
func New(d Deps) *gin.Engine {
	r := gin.New()
	r.Use(
		middleware.RequestID(),
		middleware.Recovery(d.Logger),
		middleware.AccessLog(d.Logger),
	)

	// 探活豁免「恒 200」约定，返回真实 HTTP 状态码供探针判活。
	r.GET("/health", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})

	// 微信回调：无信封，三条出口（见 CLAUDE.md > API Conventions）——
	// 处理器返回错误：空 body，让微信重推；下游给了被动回复：加密 XML 回包；
	// 其余一切（验签/解密失败、幂等命中、无处理器等）：明文 success。
	// 路由无条件注册 —— 未初始化时也必须回 success，否则微信会持续重推。
	// 管线在请求时才解析，见 callback.NewGinHandler 的 resolver 参数。
	if d.Registry != nil {
		wx := r.Group("/wx")
		wx.POST("/isv/callback",
			callback.NewGinHandler(d.Registry.Pipeline, callback.SourceComponent, d.Logger))
		wx.POST("/isv/app/:appid/callback",
			callback.NewGinHandler(d.Registry.Pipeline, callback.SourceAuthorizer, d.Logger))
	}

	// 内网接口：历史兼容信封 {code:0,msg,data}，无鉴权，靠网络隔离。
	// 就绪门在最前：未初始化时统一 1005，不让六个 handler 各自处理这件事。
	if d.Inner != nil {
		inner := r.Group("/inner")
		if d.Registry != nil {
			inner.Use(middleware.RequireInitialized(d.Registry, d.Logger))
		}
		d.Inner.Register(inner)
	}

	// 管理端：标准信封。鉴权与就绪门由 adminapi 自己按分组挂 ——
	// setup 那几个端点恰恰要在「未初始化且未登录」时可用。
	if d.Admin != nil {
		d.Admin.Register(r.Group("/api/admin/v1"))
	}
	if d.User != nil {
		d.User.Register(r.Group("/api/v1"))
	}
	if d.PublicSite != nil {
		r.GET("/api/public/v1/site", func(c *gin.Context) {
			c.Header("Cache-Control", "no-store")
			value, err := d.PublicSite.PublicSite(c.Request.Context())
			if err != nil {
				httpx.Fail(c, http.StatusInternalServerError, "读取官网设置失败", err)
				return
			}
			if c.Query("include") != "cases" {
				httpx.OK(c, value)
				return
			}
			cases := []platformsetting.PublicCase{}
			if value.HasCases {
				items, err := d.PublicSite.PublicCases(c.Request.Context())
				if err != nil {
					d.Logger.WarnContext(c.Request.Context(), "读取官网案例失败", "err", err)
				} else if len(items) > 0 {
					cases = items
				}
			}
			value.HasCases = len(cases) > 0
			httpx.OK(c, struct {
				platformsetting.PublicSite
				Cases []platformsetting.PublicCase `json:"cases"`
			}{value, cases})
		})
	}

	// 运维接口：标准信封，靠共享密钥头鉴权，由 opsapi 自己挂在组最前。
	// 刻意不挂就绪门 —— prune 不碰任何凭据，未初始化时照样该能跑。
	if d.Ops != nil {
		d.Ops.Register(r.Group("/ops"))
	}

	if d.ToAPIsWebhook != nil {
		r.POST(platformsetting.ToAPIsCallbackPath, gin.WrapH(d.ToAPIsWebhook))
	}
	if d.ProjectMCP != nil {
		r.Any("/api/v1/mcp", gin.WrapH(d.ProjectMCP))
	}
	if d.MCP != nil {
		r.Any("/mcp", gin.WrapH(d.MCP))
	}
	return r
}
