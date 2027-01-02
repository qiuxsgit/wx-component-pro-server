// Command server 是 wx-component-pro 服务商服务的 HTTP 入口。
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/aicredit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/analytics"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/bootstrap"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/config"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/filestorage"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/imagejob"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/innerapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mcp"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaclient"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/openaccount"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/opsapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/projectmcp"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/router"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/setup"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/sms"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/systemconfig"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tokenaudit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/version"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
	"github.com/gin-gonic/gin"
)

func main() {
	if err := run(); err != nil {
		slog.Error("server exited with error", "err", err)
		os.Exit(1)
	}
}

func run() error {
	// Gin 缺省跑 debug 模式：往 stdout 打整张路由表和一条「Running in debug mode」告警，
	// 全落进 server.log。生产不需要这些（本服务的路由与请求日志都走 AccessLog 中间件）。
	//
	// [重要] 兜底放在进程内而不是 `export GIN_MODE=release`：那样得在每台机的 .env 里
	// 各维护一份，漏一台就是漏一台，而这件事跟机器无关。显式设了 GIN_MODE 仍然优先 ——
	// 调试时 `GIN_MODE=debug ./bin/server` 照旧生效。
	if os.Getenv("GIN_MODE") == "" {
		gin.SetMode(gin.ReleaseMode)
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}

	logger, err := config.NewLogger(cfg.Log)
	if err != nil {
		return err
	}
	slog.SetDefault(logger)

	db, err := database.Open(context.Background(), cfg.DB)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }() //nolint:errcheck // 进程退出时释放连接池，关闭错误无处可报

	mc, err := cache.New(context.Background(), cfg.Cache)
	if err != nil {
		return err
	}

	ids := idgen.New(mc, cfg.IDGen.Offset, cfg.IDGen.Step)

	box, err := secretbox.New(cfg.Security.EncryptionKey)
	if err != nil {
		return err
	}

	sysCfgRepo := systemconfig.NewRepository(db, ids)
	sysCfgSvc := systemconfig.NewService(sysCfgRepo, box)
	adminUsers := adminuser.NewRepository(db, ids)

	// 令牌审计的写入侧。它在 main 里构造而不是藏进 bootstrap，是因为**生命周期归 main**：
	// 关闭时必须 drain + flush，那件事只有拿着 srv 的这里做得了（见下方 shutdown 段）。
	auditRepo := tokenaudit.NewRepository(db, ids)
	auditRecorder, stopAudit := newTokenAuditRecorder(cfg.Audit, auditRepo, logger)
	settings := platformsetting.NewRepositoryWithIDs(db, box, ids)
	settings.Files = filestorage.New(db, box, ids, mc)

	auth, err := config.LoadTenantAuth()
	if err != nil {
		return err
	}
	var oa *oaclient.Client
	if auth.OAKey != "" {
		oa, err = oaclient.New(auth.OAServiceURL, auth.OAKey, auth.OASecret)
		if err != nil {
			return err
		}
	}
	registry := bootstrap.New(bootstrap.Deps{
		DB: db, MC: mc, IDs: ids, Logger: logger, SysConfig: sysCfgSvc,
		Box: box, DispatchTimeout: cfg.Dispatch.Timeout,
		TokenAudit: auditRecorder, OA: oa,
	})

	setupSvc := setup.NewService(setup.Deps{
		SysConfig: sysCfgSvc,
		Store:     setup.NewRepository(db, adminUsers, sysCfgRepo),
		Registry:  registry,
		MC:        mc,
		Logger:    logger,
		TokenFile: cfg.Security.SetupTokenFile,
	})
	// Prepare 只在「已初始化但装配失败」时返回错误（比如主密钥变更）。
	// 那种情况必须启动失败：静默降级成未初始化会诱使运维重走 setup 覆盖掉好数据。
	if err := setupSvc.Prepare(context.Background()); err != nil {
		return err
	}

	openGroups := openaccount.NewRepository(db, ids)
	openAccounts := openaccount.NewService(openGroups, mc, registry.AuthorizerTokenProvider(), registry.OpenAccountClient())
	innerAPI := innerapi.New(innerapi.Deps{
		OpenAccounts:      openAccounts,
		ComponentToken:    registry.ComponentTokenProvider(),
		AuthorizerToken:   registry.AuthorizerTokenProvider(),
		AuthFlow:          registry.AuthFlowProvider(),
		AuthorizerProfile: registry.AuthorizerRepo(),
		Session:           registry,
		MPUser:            registry.MPUserProvider(),
		ComponentAppID:    registry.ComponentAppID,
		TokenAudit:        auditRecorder,
		Logger:            logger,
	})

	templatePolicies := mpdev.NewTemplateProjectRepository(db, ids)
	smsProviders := sms.NewProviderStore(db, box)
	models := oaedit.NewModelRepository(db, ids, box, cfg.OfficialAI.Endpoint, nil, "")
	agents := oaedit.NewAgentRepository(models)
	credits := aicredit.NewRepository(db, ids)
	mcpTokens := mcp.NewTokenService(mcp.NewTokenRepository(db, ids))
	adminAPI := adminapi.New(adminapi.Deps{
		OAMessages:         oa,
		Registration:       registry.Registration,
		RegistrationBridge: registry.RegistrationBridge,
		TemplatePolicies:   templatePolicies,
		Accounts:           account.NewRepository(db, ids),
		Tenants:            tenant.NewRepository(db, ids),
		SMSProviders:       smsProviders,
		Settings:           settings,
		Profiles:           registry.AuthorizerRepo(),
		UserSessions:       usersession.NewStore(mc),
		Setup:              setupSvc,
		Users:              adminUsers,
		Registry:           adminapi.FromRegistry(registry),
		Oplog:              oplog.NewRepository(db, ids),
		AdminSession:       adminsession.NewStore(mc, "wxcp:adminsess:", adminsession.TTLAdmin),
		SetupSession:       adminsession.NewStore(mc, "wxcp:setupsess:", adminsession.TTLSetup),
		MC:                 mc,
		DB:                 db,
		DashboardDB:        db,
		Logger:             logger,
		TokenAudit:         auditRecorder,

		OfficialAIModels:  models,
		AIAgents:          agents,
		MCPTokens:         mcpTokens,
		OfficialAICredits: credits,
	})

	creditService := aicredit.NewService(credits, models)
	images := &imagejob.Service{DB: db, IDs: ids, Models: models, Credits: creditService, Binding: registry.AuthorizerRepo().OABinding, Storage: imageStorage(settings)}
	stats := &analytics.Service{Store: &analytics.Repository{DB: db, IDs: ids}, Cache: mc, Tokens: registry.AuthorizerTokenProvider(), Client: wxopen.NewClient()}
	if oa != nil {
		stats.OA = oa
	}
	personalMCP := projectmcp.Services{TemplateProjects: templatePolicies, OA: oa, Cache: mc, Origins: settings.ConsoleOrigins, MP: registry.MPDev, Analytics: stats, AgencyAds: settings.AgencyAdsEnabled}
	userAPI, err := newUserAPI(auth, db, ids, mc, settings, smsProviders.Sender(mc), logger, registry.AuthorizerRepo(), adminAPI.TenantAuthorizers(), registry, templatePolicies, agents, credits, creditService, images, auditRecorder, box, personalMCP, openGroups, openAccounts, oa, stats)
	if err != nil {
		return err
	}

	personalMCP.MiniApp = userAPI.RunMiniApp
	r := router.New(router.Deps{
		Logger:     logger,
		Registry:   registry,
		Inner:      innerAPI,
		Admin:      adminAPI,
		User:       userAPI,
		PublicSite: settings,
		Ops:        newOpsAPI(cfg.Ops, auditRepo, logger, images, oa),

		ProjectMCP: projectmcp.New(&project.Store{DB: db, IDs: ids, Storage: settings.Storage}, oplog.NewRepository(db, ids), settings.ProjectMCPOrigin, personalMCP),
		MCP:        mcp.NewPlatformHandler(mcpTokens, agents, models, db, ids, settings.PlatformBaseURL, mcp.PlatformServices{SMS: smsProviders, Cache: mc}),
	})

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           r,
		ReadHeaderTimeout: 10 * time.Second,
	}

	worker, cancelWorker := context.WithCancel(context.Background())
	defer cancelWorker()
	go stats.Run(worker)
	go mpdev.RunScreenshotWorkers(worker, func(ctx context.Context) (*mpdev.Service, error) {
		if !registry.Initialized() {
			return nil, nil
		}
		return registry.MPDev(ctx)
	}, logger)
	if auth.OAKey != "" {
		go images.Poll(worker)
	}
	errCh := make(chan error, 1)
	go func() {
		// 版本号由部署脚本用 -ldflags 注入（scripts/deploy-lib.sh 的 stamp_version）。
		// 打进启动日志是排障时确认「线上跑的到底是哪个构建」最直接的手段。
		logger.Info("server starting",
			"addr", srv.Addr,
			"version", version.Version,
			"build_num", version.BuildNum,
			"build_time", version.DisplayBuildTime())
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)

	select {
	case err := <-errCh:
		return err
	case sig := <-stop:
		logger.Info("shutting down", "signal", sig.String())
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	cancelWorker()
	shutdownErr := srv.Shutdown(ctx)

	// [重要] 审计 recorder 必须在 srv.Shutdown 返回**之后**才停：那时已经没有请求
	// 还在往队列里写，drain 才能真的收干净。顺序反过来会让收尾期间到达的记录白丢。
	//
	// 复用同一个 10 秒预算：Shutdown 用掉多少，这里就只剩多少。审计落库不该
	// 在一个卡住的 DB 上把关闭流程拖成无限期。
	stopAudit(ctx)

	return shutdownErr
}

// newTokenAuditRecorder 构造令牌审计的写入侧，返回 Recorder 与它的停止函数。
//
// 关掉审计（TOKEN_AUDIT_ENABLED=false）时返回 Nop 与一个空的停止函数，
// 调用方因此不必判空 —— 采集点与关闭流程的代码在开关两侧完全一致。
func newTokenAuditRecorder(cfg config.AuditConfig, store tokenaudit.Store, logger *slog.Logger) (tokenaudit.Recorder, func(context.Context)) {
	if !cfg.Enabled {
		logger.Warn("tokenaudit: 已按配置关闭，令牌申请不会留痕")
		return tokenaudit.Nop{}, func(context.Context) {}
	}

	async := tokenaudit.NewAsync(store, tokenaudit.Config{
		QueueSize:     cfg.QueueSize,
		BatchSize:     cfg.BatchSize,
		FlushInterval: cfg.FlushInterval,
	}, logger)
	async.Start()

	return async, func(ctx context.Context) {
		if err := async.Close(ctx); err != nil {
			logger.Warn("tokenaudit: 收尾未完成", "err", err)
		}
	}
}

// newOpsAPI 构造 /ops 组；未配 OPS_TOKEN 时返回 nil，router 据此**整组不注册**。
//
// 「没配密钥 → 路由压根不存在」比「没配就放行」安全，也比「没配就 500」诚实。
func newOpsAPI(cfg config.OpsConfig, pruner opsapi.AuditPruner, logger *slog.Logger, images *imagejob.Service, oa *oaclient.Client) *opsapi.API {
	if cfg.Token == "" {
		logger.Info("opsapi: 未配置 OPS_TOKEN，/ops 组不注册")
		return nil
	}
	deps := opsapi.Deps{
		Token:      cfg.Token,
		TokenAudit: pruner,
		Logger:     logger,
	}
	if images != nil {
		deps.ImageReconcile = images.Reconcile
	}
	if oa != nil {
		deps.RunPublishDue = oa.RunPublishDue
	}
	return opsapi.New(deps)
}
