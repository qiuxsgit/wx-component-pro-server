// Package adminapi 暴露 /api/admin/v1 管理端接口。
//
// [重要] 本组用标准信封（code:200），与 /inner 的 code:0 刻意不同。
// [重要] 任何端点都不返回 token，也不返回服务商三项密钥（连掩码都不返回）。
// 响应体逐字段显式构造，禁止直接序列化内部结构体 —— 将来给内部结构体加
// token 字段时，直接序列化会静默泄露。
package adminapi

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/aicredit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/bootstrap"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpregistration"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaclient"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/setup"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/sms"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tokenaudit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
)

// SetupService 是 adminapi 需要的初始化能力，用接口而非具体类型以便单测注入 fake。
type SetupService interface {
	Initialized(ctx context.Context) bool
	Unlock(ctx context.Context, token string) error
	Complete(ctx context.Context, in setup.CompleteInput) error
}

// UserStore 是 adminapi 需要的账号能力。
type UserStore interface {
	adminsession.UserReader
	List(context.Context) ([]adminuser.User, error)
	Create(ctx context.Context, username, hash string) (*adminuser.User, error)
	Update(ctx context.Context, id int64, status *int, hash string) (*int64, error)
	TouchLogin(ctx context.Context, id int64, ip string) error
}

// Pinger 是 platform/status 需要的探活能力。*sql.DB 直接满足它，
// 收成接口只是为了让单测不必真连一个库。
type Pinger interface {
	PingContext(ctx context.Context) error
}

// Deps 是 adminapi 的依赖，由 main 构造后注入。
type Deps struct {
	OAMessages         *oaclient.Client
	Registration       RegistrationService
	RegistrationBridge *mpregistration.Bridge

	Accounts         *account.Repository
	Tenants          *tenant.Repository
	TemplatePolicies *mpdev.TemplateProjectRepository
	Profiles         *authorizer.Repository
	Settings         *platformsetting.Repository
	SMSProviders     *sms.ProviderStore
	UserSessions     *usersession.Store
	Setup            SetupService
	Users            UserStore
	Registry         Registry

	OfficialAIModels  *oaedit.ModelRepository
	AIAgents          *oaedit.AgentRepository
	MCPTokens         MCPTokenManager
	OfficialAICredits *aicredit.Repository

	// AdminSession 是管理员登录会话；SetupSession 是初始化向导解锁后的短会话。
	// 两者刻意分开：前缀与 TTL 都不同，混用会让 setup 的 15 分钟窗口变成 7 天。
	AdminSession *adminsession.Store
	SetupSession *adminsession.Store

	MC          cache.Cache
	DB          Pinger
	DashboardDB *sql.DB
	Logger      *slog.Logger

	// TokenAudit 收管理员人工作废重取的留痕。为 nil 时用 tokenaudit.Nop 兜底，
	// 现有的一大票 handler 单测因此不必各自造一个 Recorder。
	TokenAudit tokenaudit.Recorder
	Oplog      oplog.Writer
}

// API 持有 /api/admin/v1 组的处理器。
type API struct {
	d                Deps
	recheckOwnership func(*gin.Context) bool
}

// New 构造 API。
func New(d Deps) *API { return &API{d: d} }

// audit 返回审计 Recorder，未注入时退化成 Nop。
func (a *API) audit() tokenaudit.Recorder {
	if a.d.TokenAudit == nil {
		return tokenaudit.Nop{}
	}
	return a.d.TokenAudit
}

// requireInitialized 是 auth 分组的就绪门：未初始化时回 403 而非 401。
//
// [重要] 它必须挂在 adminsession.Require **之前**。未初始化时库里根本没有管理员
// 账号，会话门会先把请求判成 401「未登录」—— 前端据此跳登录页，而登录页在那个
// 状态下永远登不进去。设计文档 §5.1 那张表因此把这一格定成 403：前端靠
// 「401 跳登录 / 403 跳 setup」两分，403 是唯一能把人送到初始化向导的信号。
//
// setup 组与 auth/login 刻意不挂本门：前者正是未初始化时唯一该活着的入口；
// 后者维持既有的 401 行为（没有账号自然登不上，不需要额外解释一遍）。
func (a *API) requireInitialized() gin.HandlerFunc {
	return func(c *gin.Context) {
		// 用 Ready 而非 Initialized：前者读库自愈，多实例下本实例无需重启。
		err := a.d.Registry.Ready(c.Request.Context())
		switch {
		case err == nil:
			c.Next()
			return
		case errors.Is(err, bootstrap.ErrNotInitialized):
			httpx.ErrorS(c, httpx.SubNotInitialized, "系统尚未初始化，请先完成初始化")
		default:
			// 读库失败、主密钥解不开密文……都不是「未初始化」。
			// 说成未初始化会把人指去重走 setup，正好覆盖掉本来好好的配置。
			httpx.Fail(c, http.StatusInternalServerError, "系统就绪检查失败", err)
		}
		c.Abort()
	}
}

// Register 把路由挂到给定分组上。
//
// 分三段挂，鉴权要求各不相同：
//   - setup 组：无会话要求（unlock 之前根本没有会话），但已初始化后整组 404
//   - auth/login：无会话要求，它就是用来换会话的
//   - 其余：先过就绪门（未初始化 403），再要求管理员会话
func (a *API) Register(g *gin.RouterGroup) {
	s := g.Group("/setup")
	s.GET("/status", a.setupStatus)
	s.POST("/unlock", a.setupUnlock)
	s.POST("/complete", a.setupComplete)

	g.POST("/auth/login", a.login)
	g.GET("/platform/status", a.requireInitialized(), adminsession.RequireWithoutRenewal(a.d.AdminSession, a.d.Users), a.platformStatus)

	auth := g.Group("")
	auth.Use(a.requireInitialized())
	auth.Use(adminsession.Require(a.d.AdminSession, a.d.Users))
	auth.POST("/auth/logout", a.logout)
	auth.GET("/auth/me", a.me)
	auth.GET("/platform/dashboard", a.platformDashboard)

	// 管理端数据接口都要求管理员会话，故一律接 auth 分组。
	// 实现分别在 authorizers.go / platform.go / templates.go / tokens.go /
	// dispatch.go / mp.go。
	a.registerAdminUsers(auth)
	a.registerTenantOperations(auth)
	a.registerMiniProgramRegistration(auth)
	a.registerOfficialAIPrompts(auth)
	a.registerOfficialAIModels(auth)
	a.registerModelAccess(auth)
	a.registerOfficialAIPrices(auth)
	a.registerAIAgents(auth)
	a.registerMCPTokens(auth)
	if a.d.OfficialAICredits != nil {
		a.registerOfficialAICredits(auth)
	}
	a.registerAuthorizers(auth)
	a.registerPlatform(auth)
	a.registerPlatformOps(auth)
	a.registerTokens(auth)
	a.registerDispatch(auth)
	a.registerMP(auth)
	a.registerFiling(auth)
}

// write 注册已认证的平台写操作。操作人取自通过本次会话鉴权的数据库记录。
func (a *API) write(g *gin.RouterGroup, method, path, action string, handlers ...gin.HandlerFunc) {
	if a.d.Oplog == nil {
		g.Handle(method, path, handlers...)
		return
	}
	audit := oplog.Middleware(a.d.Oplog, action, func(c *gin.Context) (oplog.Actor, oplog.Target) {
		actor := oplog.Actor{Type: oplog.ActorPlatform, ID: adminsession.UserID(c), Name: adminsession.Subject(c)}
		return actor, a.authorizerAuditTarget(c.Request.Context(), c.Param("appid"))
	}, a.d.Logger)
	g.Handle(method, path, append([]gin.HandlerFunc{audit}, handlers...)...)
}

// Resolve the owner at the time of a platform operation. Audit lookup failures do not block the operation.
func (a *API) authorizerAuditTarget(ctx context.Context, app string) oplog.Target {
	if !appIDPattern.MatchString(app) {
		return oplog.Target{}
	}
	tid, err := a.d.Profiles.TenantOf(ctx, app)
	if err != nil && !errors.Is(err, authorizer.ErrNotFound) {
		a.d.Logger.ErrorContext(ctx, "读取平台操作审计归属失败", "appid", app, "err", err)
	}
	return oplog.Target{AppID: app, TenantID: tid}
}
