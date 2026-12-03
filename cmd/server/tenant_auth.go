package main

import (
	"database/sql"
	"fmt"
	"log/slog"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/captcha"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/config"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/sms"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/userapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/idgen"
)

func newUserAPI(db *sql.DB, ids *idgen.Generator, mc cache.Cache, logger *slog.Logger, profiles *authorizer.Repository, handlers adminapi.TenantAuthorizers, flow userapi.AuthorizationFlow, templatePolicies *mpdev.VisibilityRepository) (*userapi.API, error) {
	cfg, err := config.LoadTenantAuth()
	if err != nil {
		return nil, err
	}
	var sender sms.Sender
	if cfg.SMS.Enabled() {
		sender, err = sms.NewAliyun(cfg.SMS.AccessKeyID, cfg.SMS.AccessKeySecret, cfg.SMS.SignName, cfg.SMS.TemplateCode)
		if err != nil {
			return nil, fmt.Errorf("初始化阿里云短信: %w", err)
		}
	}

	settings := platformsetting.NewRepository(db)
	tenants := tenant.NewRepository(db, ids)
	return userapi.New(userapi.Deps{
		TemplatePolicies: templatePolicies,
		Ownership:        profiles,
		Claims:           profiles,
		AuthFlow:         flow,
		RedirectHosts:    cfg.RedirectHosts,
		Profiles:         profiles,
		Authorizers:      handlers,
		Accounts:         account.NewRepository(db, ids),
		Tenants:          tenants,
		Management:       tenants,
		Oplog:            oplog.NewRepository(db, ids),
		Settings:         settings,
		Cache:            mc,
		Captcha:          captcha.NewImage(mc),
		SMS:              sms.NewService(mc, sender, settings, logger),
		Sessions:         usersession.NewStore(mc),
		Logger:           logger,
	}), nil
}
