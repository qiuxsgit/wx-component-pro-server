package main

import (
	"database/sql"
	"errors"
	"log/slog"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/aicredit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/analytics"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/bootstrap"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/captcha"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/config"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/imagejob"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpregistration"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaclient"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/openaccount"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/projectmcp"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/sms"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tokenaudit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/userapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
)

func newUserAPI(cfg config.TenantAuthConfig, db *sql.DB, ids *idgen.Generator, mc cache.Cache, settings *platformsetting.Repository, sender sms.Sender, logger *slog.Logger, profiles *authorizer.Repository, handlers adminapi.TenantAuthorizers, registry *bootstrap.Registry, templatePolicies *mpdev.TemplateProjectRepository, agents *oaedit.AgentRepository, credits *aicredit.Repository, creditService *aicredit.Service, images *imagejob.Service, audit tokenaudit.Recorder, box *secretbox.Box, personalMCP projectmcp.Services, openGroups *openaccount.Repository, openAccounts *openaccount.Service, oa *oaclient.Client, stats *analytics.Service) (*userapi.API, error) {
	if cfg.OAKey != "" {
		if _, redisBacked := mc.(*cache.Redis); !redisBacked {
			return nil, errors.New("OA 服务间认证需要 Redis 原子防重放")
		}
	}
	tenants := tenant.NewRepository(db, ids)
	return userapi.New(userapi.Deps{
		Analytics:  stats,
		OpenGroups: openGroups, OpenAccounts: openAccounts, UnionIDs: openAccounts, OAUnionID: oa,
		MCP:              personalMCP,
		OA:               userapi.OAIntegration{SyncAccounts: profiles.SyncAccounts, PublicSite: settings.PublicSite, Origins: settings.ConsoleOrigins, Key: cfg.OAKey, Secret: cfg.OASecret, Profiles: profiles, Platform: registry, Storage: settings.Storage, Invalidate: registry.InvalidateOAToken, Exchange: registry.OAExchangeWebCode},
		Projects:         &project.Store{DB: db, IDs: ids, Storage: settings.Storage},
		KeyBox:           box,
		AccessKeys:       tenants,
		KeyTokens:        registry.AuthorizerTokenProvider(),
		TokenAudit:       audit,
		TemplatePolicies: templatePolicies,
		Ownership:        profiles,
		Claims:           profiles,
		AuthFlow:         registry,
		Registration: mpregistration.New(mpregistration.Deps{
			Store: mpregistration.NewRepository(db, ids), WeChat: registry,
			Tokens: registry.AuthorizerTokenProvider(), Flow: registry, Claims: profiles,
			Hosts: settings.RedirectHosts, Logger: logger,
		}),
		RedirectHosts: settings.RedirectHosts,
		PublicOrigins: settings.PublicOrigins,
		Profiles:      profiles,
		Authorizers:   handlers,
		Accounts:      account.NewRepository(db, ids),
		Tenants:       tenants,
		Management:    tenants,
		Oplog:         oplog.NewRepository(db, ids),
		Settings:      settings,
		Cache:         mc,
		Captcha:       captcha.NewImage(mc),
		SMS:           sms.NewService(mc, sender, settings, logger),
		Sessions:      usersession.NewStore(mc),
		Logger:        logger,

		OfficialAI:          agents.Resolve,
		OfficialAIAvailable: agents.Available,
		ImageJobs:           images,
		OfficialAICredits:   creditService,
		WorkspaceCredits:    credits,
	}), nil
}
