package component

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
)

// CacheKeyVerifyTicket 是当前 ticket 的缓存键。
const CacheKeyVerifyTicket = "wxcp:comp:ticket"

// ticketTTL 是微信 ticket 的有效期。
const ticketTTL = 12 * time.Hour

// ticketHandler 处理 component_verify_ticket 推送：落库 + 写缓存。
type ticketHandler struct {
	repo           *Repository
	mc             cache.Cache
	componentAppID string
	logger         *slog.Logger
}

// NewTicketHandler 构造 ticket 处理器。
func NewTicketHandler(repo *Repository, mc cache.Cache, componentAppID string, logger *slog.Logger) callback.Handler {
	return &ticketHandler{repo: repo, mc: mc, componentAppID: componentAppID, logger: logger}
}

func (h *ticketHandler) Handle(ctx context.Context, m *callback.Message) error {
	if m.ComponentVerifyTicket == "" {
		return fmt.Errorf("component: ticket 推送缺少 ComponentVerifyTicket 字段")
	}

	expires := time.Now().Add(ticketTTL)
	secret := &Secret{
		ComponentAppID: h.componentAppID,
		Kind:           KindVerifyTicket,
		Value:          m.ComponentVerifyTicket,
		ExpiresAt:      &expires,
	}
	if err := h.repo.Upsert(ctx, secret); err != nil {
		return err
	}

	// S0 的验收信号就是「持续收到并落库 ticket」：没有这条日志，日志层面无法区分
	// 「收到并落库了 ticket」与「微信根本没推」，只能连库查表验证。凭据必须脱敏，
	// 只留前 4 位 + 长度，绝不打完整 ticket；ticket 理论上可能短于 4 位，取前缀前先判长度。
	v := m.ComponentVerifyTicket
	prefix := v
	if len(v) > 4 {
		prefix = v[:4]
	}
	h.logger.Info("component: ticket 已更新",
		"ticket_prefix", prefix, "ticket_len", len(v), "expires_at", expires)

	// 缓存失败不算致命：DB 已是真相源，下次读会回源。只记 Warn，不能把它当致命错误上抛——
	// 否则 Redis 抖动期间会在 callback_event 里产生一批「状态=失败、数据其实完全正确」的行，
	// 误导排障结论，也会被将来基于 process_status 的补偿逻辑重复处理。
	if err := h.mc.Set(ctx, CacheKeyVerifyTicket, m.ComponentVerifyTicket, ticketTTL); err != nil {
		h.logger.Warn("component: 写 ticket 缓存失败，DB 已落库，下次读会回源", "err", err)
	}
	return nil
}
