package callback

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Emit 把一条**本服务自己生成**的授权方事件当作回调处理：落流水、下推给下游。
//
// plainXML 是与微信事件同形状的明文 XML，逐字节作为下推请求体。
// 它和微信推来的事件走同一套落库与转发，所以失败在 callback_event 里可见，
// 也能用管理端回放补投：
//   - raw_encrypted 存的是用服务商密钥加密后的 plainXML，回放时照常解密、校验 AppId
//   - 路由键不在处理器表里，回放落到兜底转发器，与业务消息同路
//
// 与 Process 的差别：
//   - 不验签、不查 Redis 幂等：报文是自己生成的，没有重复投递；DB 唯一键仍兜底
//   - 没有微信重推兜底：下推失败只标 failed 并返回错误，补救靠回放
//   - 下游的被动回复被丢弃：没有可以送回的微信请求
//
// 返回的错误只用于调用方记日志，调用方不应因此让自己的业务失败。
func (p *Pipeline) Emit(ctx context.Context, authorizerAppID string, plainXML []byte) error {
	if authorizerAppID == "" {
		return errors.New("callback.Emit: 授权方 appid 为空")
	}
	m, err := parseMessage(plainXML)
	if err != nil {
		return fmt.Errorf("callback.Emit: %w", err)
	}
	if m.InfoType != "" || m.Event == "" {
		return fmt.Errorf("callback.Emit: 只接受授权方事件（MsgType=event 且无 InfoType）")
	}
	m.AuthorizerAppid = authorizerAppID

	encrypted, err := p.crypto.Encrypt(plainXML, p.crypto.AppID())
	if err != nil {
		return fmt.Errorf("callback.Emit 加密: %w", err)
	}
	payload, err := m.payloadJSON()
	if err != nil {
		return err
	}

	key := m.idempotencyKey()
	event := &Event{
		Source:          SourceAuthorizer,
		AuthorizerAppID: authorizerAppID,
		MsgType:         m.MsgType,
		IdempotencyKey:  key,
		RawEncrypted:    encrypted,
		Payload:         payload,
		ProcessStatus:   StatusReceived,
		ReceivedAt:      time.Now(),
	}
	if p.tenantOf != nil {
		id, err := p.tenantOf(ctx, authorizerAppID)
		if err != nil {
			p.logger.Warn("callback.Emit: 获取租户快照失败", "appid", authorizerAppID, "err", err)
		} else {
			event.TenantID = id
		}
	}

	insertCtx, cancel := persistCtx(ctx)
	mode, err := p.repo.InsertOrReclaim(insertCtx, event)
	cancel()
	if err != nil {
		return fmt.Errorf("callback.Emit 落库: %w", err)
	}
	if mode == ModeSkip {
		p.logger.Info("callback.Emit: 同一事件已落过库，跳过", "idempotency_key", key)
		return nil
	}

	route := m.routingKey()
	if p.authorizerFallback == nil {
		p.markSkipped(ctx, event.ID, "未装配事件下推转发器")
		return nil
	}
	d := Delivery{
		TenantID:       event.TenantID,
		EventID:        event.ID,
		IdempotencyKey: key,
		Attempt:        attemptOf(mode),
	}
	_, err = p.authorizerFallback.HandleWithReply(ctx, m, d)
	var skip *SkipError
	switch {
	case errors.As(err, &skip):
		p.logger.Info("callback.Emit: 已决定不下推", "routing_key", route,
			"event_id", event.ID, "reason", skip.Reason)
		p.markSkipped(ctx, event.ID, skip.Reason)
		return nil
	case err != nil:
		p.markProcessed(ctx, event.ID, StatusFailed, err.Error())
		return fmt.Errorf("callback.Emit 下推 %s: %w", route, err)
	}
	p.markSucceeded(ctx, event.ID)
	return nil
}
