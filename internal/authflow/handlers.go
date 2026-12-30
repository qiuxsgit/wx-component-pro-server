package authflow

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
)

// authorizedHandler 处理 authorized 与 updateauthorized——两者的报文都带 AuthorizationCode，
// 处理方式完全一致：拿它去换授权信息并落库。
//
// [注] 不能把这两个事件只打一行日志就丢弃：那样授权方在微信侧变更权限集时
// 本服务完全感知不到。
type authorizedHandler struct {
	svc    *Service
	logger *slog.Logger
	// infoType 取 callback 的 InfoType 常量，不写字面量：值域与 callback.Pipeline
	// 完全相同，写死字面量一旦与常量走偏，日志与错误信息就指向一个不存在的事件类型。
	infoType string
}

// NewAuthorizedHandler 处理新增授权事件。
func NewAuthorizedHandler(svc *Service, logger *slog.Logger) callback.Handler {
	return &authorizedHandler{svc: svc, logger: logger, infoType: callback.InfoTypeAuthorized}
}

// NewUpdateAuthorizedHandler 处理更新授权事件（权限集变更）。
func NewUpdateAuthorizedHandler(svc *Service, logger *slog.Logger) callback.Handler {
	return &authorizedHandler{svc: svc, logger: logger, infoType: callback.InfoTypeUpdateAuthorized}
}

func (h *authorizedHandler) Handle(ctx context.Context, m *callback.Message) error {
	if m.AuthorizationCode == "" {
		// 没有授权码就换不到 refresh_token，静默跳过等于丢掉这次授权。
		return fmt.Errorf("authflow.%s: 事件缺少 AuthorizationCode (appid=%s)", h.infoType, m.AuthorizerAppid)
	}

	appID, err := h.svc.exchange(ctx, m.AuthorizationCode, true, "")
	if err != nil {
		return fmt.Errorf("authflow.%s: %w", h.infoType, err)
	}
	// 日志键统一用 info_type：callback.Pipeline 打的也是 info_type，值域完全相同。
	// 两边键名不一致会让「按 info_type=authorized 捞日志」漏掉 authflow 这半条链路。
	h.logger.Info("authflow: 授权事件已处理", "info_type", h.infoType, "appid", appID)
	if h.svc.RecoverRegistration != nil {
		if err := h.svc.RecoverRegistration(ctx, appID); err != nil {
			h.logger.Warn("小程序注册归属需刷新核实", "appid", appID)
		}
	}
	return nil
}

// unauthorizedHandler 处理取消授权：置状态失效并记录取消时间。
// 刻意**不删除** refresh_token —— 商户可能重新授权，且流水本身有审计价值。
type unauthorizedHandler struct {
	store  AuthorizerStore
	logger *slog.Logger
}

// NewUnauthorizedHandler 处理取消授权事件。
func NewUnauthorizedHandler(store AuthorizerStore, logger *slog.Logger) callback.Handler {
	return &unauthorizedHandler{store: store, logger: logger}
}

func (h *unauthorizedHandler) Handle(ctx context.Context, m *callback.Message) error {
	if m.AuthorizerAppid == "" {
		return fmt.Errorf("authflow.unauthorized: 事件缺少 AuthorizerAppid")
	}

	// 用事件自带的 CreateTime 而非本地当前时间：重放历史事件时时间才是对的。
	at := time.Unix(m.CreateTime, 0)
	if m.CreateTime <= 0 {
		at = time.Now()
	}

	if err := h.store.SetAuthStatus(ctx, m.AuthorizerAppid, authorizer.AuthStatusUnauthorized, at); err != nil {
		return fmt.Errorf("authflow.unauthorized(%s): %w", m.AuthorizerAppid, err)
	}
	h.logger.Info("authflow: 授权已取消", "appid", m.AuthorizerAppid, "at", at)
	return nil
}
