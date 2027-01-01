// Package bootstrap 是运行时装配中枢。
//
// 服务商凭据不再来自环境变量，所以进程可以在「未初始化」状态下正常监听端口：
// Registry 持有一个 atomic.Pointer[Components]，未初始化时为 nil。三类入口
// （/wx、/inner、/api/admin/v1）在请求时向它取组件，取不到就按各自的信封规则降级。
//
// 多实例部署下，实例 A 完成 setup 后实例 B 无需重启：B 的下一个请求会触发
// Components() 重新读库并自行装配（singleflight 保证并发只装一次）。
package bootstrap

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authflow"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/component"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/config"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/dispatch"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/filestorage"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpfiling"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpregistration"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpversion"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaclient"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/systemconfig"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tokenaudit"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxcrypto"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

// ErrNotInitialized 表示系统尚未初始化。它就是 systemconfig.ErrNotInitialized，
// 转发出来是为了让上层只依赖 bootstrap 一个包。
var ErrNotInitialized = systemconfig.ErrNotInitialized

// Components 是一组「依赖服务商凭据才能构造」的运行时组件。
// 它整体替换，不做部分更新——半新半旧的组合没有任何合理语义。
type Components struct {
	ComponentAppID  string
	Crypto          *wxcrypto.Crypto
	Pipeline        *callback.Pipeline
	ComponentToken  *component.TokenService
	AuthorizerToken *authorizer.TokenService
	AuthFlow        *authflow.Service
	MPDev           *mpdev.Service
	MPFiling        *mpfiling.Service
}

// credLoader 抽出「从哪里拿解密后的凭据」，便于单测注入。
type credLoader interface {
	Load(ctx context.Context) (config.ComponentConfig, error)
}

// sysConfigLoader 把 systemconfig.Service 适配成 credLoader（丢掉用不上的 initializedAt）。
type sysConfigLoader struct{ svc *systemconfig.Service }

func (l sysConfigLoader) Load(ctx context.Context) (config.ComponentConfig, error) {
	cred, _, err := l.svc.Load(ctx)
	return cred, err
}

// Deps 是 Registry 的构造依赖。这些都不依赖服务商凭据，进程启动即可获得。
type Deps struct {
	DB        *sql.DB
	MC        cache.Cache
	IDs       *idgen.Generator
	Logger    *slog.Logger
	SysConfig *systemconfig.Service

	// Box 是凭据加密主密钥，给 dispatch 用（它是全仓第二处持 Box 的域）。
	// SysConfig 已经持有同一个 Box，但那是它的私有字段 —— 借出来只会让
	// systemconfig 多一个"顺手当密钥服务用"的出口。
	Box *secretbox.Box

	// DispatchTimeout 是单次事件下推的整体超时；零值取 dispatch.DefaultTimeout。
	DispatchTimeout time.Duration

	// TokenAudit 收「本服务向微信取号」的留痕。为 nil 时装 tokenaudit.Nop，
	// 装配代码因此不必各处判空（admin-cli 与单测正是走这条路）。
	TokenAudit tokenaudit.Recorder
	OA         *oaclient.Client
}

// Registry 持有当前组件与不依赖凭据的仓储。
type Registry struct {
	mc     cache.Cache
	logger *slog.Logger
	loader credLoader
	wx     *wxopen.Client

	componentRepo      *component.Repository
	callbackRepo       *callback.Repository
	authorizerRepo     *authorizer.Repository
	mpVersionRepo      *mpversion.Repository
	files              *filestorage.Repository
	filingLibrary      *mpfiling.MaterialLibrary
	Registration       *mpregistration.Service
	RegistrationBridge *mpregistration.Bridge
	filingPhone        func(context.Context) (string, error)
	oa                 *oaclient.Client

	// 事件下推的两半都**不依赖服务商凭据**，所以在 New 里就建好，不进 build：
	// 配置读写与转发都只需要 DB + 主密钥。build 只负责把转发器挂上管线的兜底槽位。
	dispatchSvc *dispatch.Service
	forwarder   *dispatch.Forwarder

	// 审计仓储与既有几个仓储同理：不依赖服务商凭据，New 里就建好。
	// tokenAudit 则是写入侧，由 main 构造并持有生命周期（它要在关闭时 flush）。
	tokenAuditRepo *tokenaudit.Repository
	tokenAudit     tokenaudit.Recorder

	cur atomic.Pointer[Components]
	sf  singleflight.Group

	// mu 让两条装配路径互斥：Components 的读库自愈与 Assemble 的显式装配。
	// 没有它，两者可能同时 build 出组件后 last-writer-wins。
	mu sync.Mutex
}

// loadTimeout 是读库取凭据的上限。Components 会剥掉调用方的取消信号（见下），
// 必须自带超时，否则一次挂死的读库会让整条飞行永不返回。
const loadTimeout = 10 * time.Second

// New 构造 Registry：立刻建好全部不依赖凭据的东西，凭据相关的推迟到 Components()。
func New(d Deps) *Registry {
	files := filestorage.New(d.DB, d.Box, d.IDs, d.MC)
	settings := platformsetting.NewRepository(d.DB, d.Box)
	dispatchSvc := dispatch.NewService(dispatch.NewRepository(d.DB, d.IDs), d.Box)
	audit := d.TokenAudit
	if audit == nil {
		audit = tokenaudit.Nop{}
	}
	r := &Registry{
		oa:             d.OA,
		mc:             d.MC,
		logger:         d.Logger,
		loader:         sysConfigLoader{svc: d.SysConfig},
		wx:             wxopen.NewClient(),
		componentRepo:  component.NewRepository(d.DB, d.IDs),
		callbackRepo:   callback.NewRepository(d.DB, d.IDs),
		authorizerRepo: authorizer.NewRepository(d.DB, d.IDs),
		mpVersionRepo:  mpversion.NewRepository(d.DB, d.IDs),
		files:          files,
		filingLibrary:  mpfiling.NewMaterialLibrary(mpfiling.NewRepository(d.DB, d.IDs, d.Box), files.Storage),
		filingPhone:    settings.MPFilingPhone,
		tokenAuditRepo: tokenaudit.NewRepository(d.DB, d.IDs),
		tokenAudit:     audit,
		dispatchSvc:    dispatchSvc,
		forwarder: dispatch.NewForwarder(dispatch.ForwarderDeps{
			Endpoints: dispatchSvc,
			Timeout:   d.DispatchTimeout,
			Logger:    d.Logger,
		}),
	}
	r.Registration = mpregistration.New(mpregistration.Deps{
		Store: mpregistration.NewRepository(d.DB, d.IDs), WeChat: r, Direct: r.wx, Box: d.Box, Phone: r.filingPhone,
		ComponentToken: r.ComponentTokenProvider().Token, Tokens: r.AuthorizerTokenProvider(), Flow: r, Claims: r.authorizerRepo,
		Hosts: settings.RedirectHosts, Logger: d.Logger,
	})
	r.RegistrationBridge = mpregistration.NewBridge(d.MC, d.Box, settings.ConsoleOrigins)
	return r
}

// DispatchService 返回事件下推配置服务。不依赖初始化状态 ——
// 下推配置是本地配置，没有服务商凭据也读得写得（虽然那时不会有回调进来）。
func (r *Registry) DispatchService() *dispatch.Service { return r.dispatchSvc }

// ComponentRepo 返回服务商凭据仓储。不依赖初始化状态。
func (r *Registry) ComponentRepo() *component.Repository { return r.componentRepo }

// CallbackRepo 返回回调流水仓储。不依赖初始化状态。
func (r *Registry) CallbackRepo() *callback.Repository { return r.callbackRepo }

// AuthorizerRepo 返回授权方仓储。不依赖初始化状态——
// 管理端的授权方列表在未初始化时也读得出来（虽然那时表大概率是空的）。
func (r *Registry) AuthorizerRepo() *authorizer.Repository { return r.authorizerRepo }

// MPVersionRepo 返回小程序版本流水仓储。不依赖初始化状态 ——
// 版本流水是本地记账，未初始化时也读得出来（虽然那时表大概率是空的）。
func (r *Registry) MPVersionRepo() *mpversion.Repository { return r.mpVersionRepo }

// TokenAuditRepo 返回令牌审计仓储。不依赖初始化状态 ——
// 审计流水是本地记账，未初始化时也读得出来。
func (r *Registry) TokenAuditRepo() *tokenaudit.Repository { return r.tokenAuditRepo }

// ComponentAppID 返回当前服务商 appid；未初始化时为空串。
func (r *Registry) ComponentAppID() string {
	if c := r.cur.Load(); c != nil {
		return c.ComponentAppID
	}
	return ""
}

// Initialized 无副作用地判断是否已装配。不触发读库自愈。
func (r *Registry) Initialized() bool { return r.cur.Load() != nil }

// Components 返回当前组件；未初始化时尝试读库自愈装配一次。
//
// [重要] 未初始化是「否定结果不缓存」的：每次调用都重新问一遍库，因为别的实例
// 可能刚刚完成 setup。代价是未初始化期间每个请求一次单行表查询——
// 这段时间本来就没有正常流量，可以接受。
func (r *Registry) Components(ctx context.Context) (*Components, error) {
	if c := r.cur.Load(); c != nil {
		return c, nil
	}

	v, err, _ := r.sf.Do("load", func() (any, error) {
		// 双检：等在 singleflight 上的这段时间里，别人可能已经装配好了。
		if c := r.cur.Load(); c != nil {
			return c, nil
		}
		// [重要] 剥掉调用方的取消信号。singleflight 只跑第一个调用者的函数，
		// 它的 ctx 被闭包捕获；那个请求一断连（/inner 超时、管理端关页面），
		// 同一飞行里**所有**等待者都会拿到 context.Canceled 而不是 ErrNotInitialized，
		// 上层判 errors.Is(err, ErrNotInitialized) 就会误走 500。
		// 剥掉之后必须自带超时，否则挂死的读库永不返回。
		loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), loadTimeout)
		defer cancel()

		cred, err := r.loader.Load(loadCtx)
		if err != nil {
			return nil, err
		}
		return r.assembleAndStore(cred)
	})
	if err != nil {
		return nil, err
	}
	return v.(*Components), nil
}

// Ready 触发一次惰性装配并只返回错误，供就绪门中间件使用。
func (r *Registry) Ready(ctx context.Context) error {
	_, err := r.Components(ctx)
	return err
}

// Assemble 用给定凭据就地装配并装入。setup 完成后由同进程直接调用，
// 省掉一次「写库 → 再读回来」的往返。
//
// [重要] 它**不走 singleflight**，这一点是刻意的且不可改回去。
// singleflight 的搭车者不执行自己的函数，只接收先到者的返回值。若 Assemble 与
// Components() 共用一个 key，那么当 Components() 正在读库（未初始化、即将返回
// ErrNotInitialized）时提交初始化，Assemble 会在**完全没碰过 cred** 的情况下
// 返回 ErrNotInitialized —— setup.Complete 提前失败、凭据永不落库，
// 而用户看到的错误与真实原因毫无关系。更坏的一支：若那次飞行读到别的实例刚写入的行
// 并装配成功，Assemble 会搭车拿到 nil 错误，于是 setup 认定成功并把自己的凭据写库，
// 造成「内存里跑 A、库里是 B」且 cur != nil 后永不自愈。
// 去重对 Assemble 也没有价值：build 是纯 CPU、零 I/O。互斥由 assembleAndStore 的 mu 保证。
func (r *Registry) Assemble(ctx context.Context, cred config.ComponentConfig) (*Components, error) {
	// 调用方已经放弃就不必白装配一次。
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return r.assembleAndStore(cred)
}

// assembleAndStore 装配成功才 Store —— 失败时绝不留下半残组件。
// mu 让 Components 的读库自愈与 Assemble 的显式装配互斥。
func (r *Registry) assembleAndStore(cred config.ComponentConfig) (*Components, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	c, err := r.build(cred)
	if err != nil {
		return nil, err
	}
	r.cur.Store(c)
	r.logger.Info("bootstrap: 运行时组件已装配", "component_appid", cred.AppID)
	return c, nil
}

// Validate 校验凭据能否装配出组件，但**不装入**。
//
// setup 用它在写库之前把非法凭据挡掉。之所以要和 Assemble 分开：Assemble 会
// r.cur.Store(c)，一旦它先于写库执行，而写库随后失败，进程就卡在
// 「内存已初始化、库里空白」——Initialized() 返回 true 让 setup.Complete 的守卫
// 拒绝重试、/setup 变 404，而配置根本没存下来，只能重启才能恢复。
// build 是纯 CPU 且一辈子只跑一次，多跑一遍换掉这个卡死状态是划算的。
func (r *Registry) Validate(cred config.ComponentConfig) error {
	_, err := r.build(cred)
	return err
}

// NewForTest 构造一个只带 credLoader 的 Registry，供本包单测使用。
// 仓储字段为 nil：单测只验装配状态机，不碰 SQL。
//
// 测试专用构造器放在生产文件里是刻意的：Go 的包外测试（package bootstrap_test）
// 访问不到未导出字段，而单独建 export_test.go 对这一个函数来说是过度设计。
func NewForTest(loader credLoader) *Registry {
	return &Registry{
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		loader: loader,
		wx:     wxopen.NewClient(),
		// 不能留 nil：build 装的取号回调会无条件调它。
		tokenAudit: tokenaudit.Nop{},
	}
}
