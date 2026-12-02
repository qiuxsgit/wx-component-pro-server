package mpdev

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpversion"
)

// 代码审核结果处理器。
//
// [重要] 审核状态**不轮询**（设计 §8）：weapp_audit_success / weapp_audit_fail
// 是微信主动推送的事件，收到即更新 mp_version。不需要定时打微信查审核状态。
//
// [重要] 这三个事件走的是**授权方**回调（MsgType=event + Event），
// 报文体里没有 authorizer_appid —— 它由管线从 URL 路径补进 Message.AuthorizerAppid。

// auditResultHandler 处理审核通过 / 驳回。两者只差落哪个 stage 与取哪个时间戳，
// 因此共用一个类型：结构上就不可能日后各自漂移。
type auditResultHandler struct {
	svc    *Service
	stage  string
	logger *slog.Logger
}

// NewAuditSuccessHandler 处理 weapp_audit_success。
func NewAuditSuccessHandler(svc *Service, logger *slog.Logger) callback.Handler {
	return &auditResultHandler{svc: svc, stage: mpversion.StageAuditOK, logger: logger}
}

// NewAuditFailHandler 处理 weapp_audit_fail。
func NewAuditFailHandler(svc *Service, logger *slog.Logger) callback.Handler {
	return &auditResultHandler{svc: svc, stage: mpversion.StageAuditFail, logger: logger}
}

func (h *auditResultHandler) Handle(ctx context.Context, m *callback.Message) error {
	appID := m.AuthorizerAppid
	if appID == "" {
		// 重放历史事件时会走到这里：报文体里本来就没有 appid，
		// 而重放入口拿的是流水行的 authorizer_appid 列——列为空说明那条流水
		// 本身就来自不带 appid 的路径，只能改用「与微信校准」。
		return ErrMissingAppID
	}

	row, err := h.svc.rowForAudit(ctx, appID, 0, "")
	if err != nil {
		return err
	}

	at := auditEventTime(m)
	row.Stage = h.stage
	row.AuditReason = m.Reason
	row.AuditScreenshot = m.ScreenShot
	row.AuditedAt = &at
	if err := h.svc.d.Versions.Update(ctx, row); err != nil {
		return fmt.Errorf("mpdev.auditResultHandler 落库: %w", err)
	}

	// 驳回原因是给人看的正常业务信息，不是凭据，可以进日志。
	h.logger.Info("mpdev: 收到代码审核结果",
		"appid", appID, "stage", h.stage, "audit_id", row.AuditID, "reason", m.Reason)
	return nil
}

// NewAuditDelayHandler 处理 weapp_audit_delay。
//
// 延后不是终态，只在备注里留一笔 —— 不改 stage。设计只要求两个处理器，
// 这第三个是顺手补的：不注册它，每次延后推送都会在日志里留一条
// 「未注册的回调类型」，久了会让那条真正有用的告警变成噪声。
func NewAuditDelayHandler(svc *Service, logger *slog.Logger) callback.Handler {
	return &auditDelayHandler{svc: svc, logger: logger}
}

type auditDelayHandler struct {
	svc    *Service
	logger *slog.Logger
}

func (h *auditDelayHandler) Handle(ctx context.Context, m *callback.Message) error {
	appID := m.AuthorizerAppid
	if appID == "" {
		return ErrMissingAppID
	}

	row, err := latestOrNil(h.svc.d.Versions.LatestByStage(ctx, appID, mpversion.StageAuditing))
	if err != nil {
		return fmt.Errorf("mpdev.auditDelayHandler 查进行中审核: %w", err)
	}
	if row == nil {
		h.logger.Warn("mpdev: 收到审核延后通知但本地没有进行中的审核", "appid", appID)
		return nil
	}

	row.Note = appendNote(row.Note, "微信通知审核延后于 "+auditEventTime(m).Format(time.RFC3339))
	if err := h.svc.d.Versions.Update(ctx, row); err != nil {
		return fmt.Errorf("mpdev.auditDelayHandler 落库: %w", err)
	}
	h.logger.Info("mpdev: 审核延后", "appid", appID, "audit_id", row.AuditID)
	return nil
}

// auditEventTime 取事件自带的时间戳，用于重放历史事件时时间也对。
// 优先级：专用时间字段 → CreateTime → 本地时间。
func auditEventTime(m *callback.Message) time.Time {
	for _, ts := range []int64{m.SuccTime, m.FailTime, m.DelayTime, m.CreateTime} {
		if ts > 0 {
			return time.Unix(ts, 0)
		}
	}
	return time.Now()
}
