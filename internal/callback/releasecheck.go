package callback

import (
	"context"
	"encoding/xml"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/releasecheck"
)

type releaseCheck struct {
	dedicated bool
	passive   bool
	code      string
	emptyAck  bool
}

func detectReleaseCheck(m *Message, source int8, appID string) releaseCheck {
	switch m.InfoType {
	case InfoTypeAuthorized, InfoTypeUpdateAuthorized, InfoTypeUnauthorized:
		// 授权事件不能抢在检测文本之前消耗一次性授权码。
		_, ok := releasecheck.Lookup(m.AuthorizerAppid)
		return releaseCheck{dedicated: ok}
	}
	if source != SourceAuthorizer {
		return releaseCheck{}
	}
	account, ok := releasecheck.Lookup(appID)
	if !ok {
		return releaseCheck{dedicated: releasecheck.IsTestUser(m.ToUserName)}
	}
	check := releaseCheck{dedicated: true}
	// 路径不在消息签名内，必须同时核对密文里的原始 ID。
	if m.AuthorizerAppid != appID || m.ToUserName != account.UserName || m.FromUserName == "" || m.InfoType != "" || m.MsgType != "text" {
		return check
	}
	if account.Official && m.Content == "TESTCOMPONENT_MSG_TYPE_TEXT" {
		check.passive = true
	} else if code, found := strings.CutPrefix(m.Content, "QUERY_AUTH_CODE:"); found && strings.TrimSpace(code) != "" {
		check.code = code
		check.emptyAck = account.Official
	}
	return check
}

func (p *Pipeline) handleReleaseCheck(ctx context.Context, in Incoming, m *Message, d Delivery, check releaseCheck) (Result, error) {
	if check.passive {
		body, err := xml.Marshal(struct {
			XMLName                  xml.Name `xml:"xml"`
			ToUserName, FromUserName string
			CreateTime               int64
			MsgType, Content         string
		}{
			ToUserName: m.FromUserName, FromUserName: m.ToUserName, CreateTime: time.Now().Unix(),
			MsgType: "text", Content: "TESTCOMPONENT_MSG_TYPE_TEXT_callback",
		})
		if err != nil {
			return p.markFailure(ctx, d, "release_check", err)
		}
		reply, err := p.sealReply(body, in.Timestamp, in.Nonce)
		if err != nil {
			return p.markFailure(ctx, d, "release_check", err)
		}
		p.markSucceeded(ctx, d.EventID)
		return Result{Reply: reply}, nil
	}
	if check.code == "" {
		p.markSkipped(ctx, d.EventID, "全网发布专用号，跳过常规处理")
		return Result{}, nil
	}
	res := Result{EmptyAck: check.emptyAck}
	if p.replyReleaseCheck == nil {
		p.markProcessed(ctx, d.EventID, StatusFailed, "全网发布检测未发送，请重新发起检测")
		return res, nil
	}
	// 应答后再调用微信，避免接口耗时占用公众号的 5 秒响应窗口。
	res.afterResponse = func() {
		sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		defer cancel()
		if err := p.replyReleaseCheck(sendCtx, m.AuthorizerAppid, m.FromUserName, check.code); err != nil {
			p.markProcessed(sendCtx, d.EventID, StatusFailed, err.Error())
			p.logger.Error("全网发布检测失败", "event_id", d.EventID, "err", err)
			return
		}
		p.markSucceeded(sendCtx, d.EventID)
	}
	return res, nil
}
