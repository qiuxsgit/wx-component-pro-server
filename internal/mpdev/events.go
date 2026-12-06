package mpdev

import (
	"context"
	"encoding/xml"
	"time"
)

// cdata 让字符串以 <![CDATA[...]]> 落进所属元素，与微信报文的写法一致。
type cdata struct {
	Value string `xml:",cdata"`
}

// auditActionXML 是提审 / 撤回事件的报文，形状与微信的授权方事件相同。
//
// 没有 FromUserName：这不是某个用户触发的事件。AuditId 必须带上 ——
// 下游按去掉 FromUserName 后的报文摘要去重，同一秒内两次不同提审只能靠它区分。
type auditActionXML struct {
	XMLName    xml.Name `xml:"xml"`
	ToUserName cdata    `xml:"ToUserName"`
	CreateTime int64    `xml:"CreateTime"`
	MsgType    cdata    `xml:"MsgType"`
	Event      cdata    `xml:"Event"`
	AuditID    int64    `xml:"AuditId"`
}

// emitAuditAction 在微信侧提审 / 撤回成功后通知下游。
//
// [重要] 失败只记日志，不影响调用方的返回：微信侧已经成功了，把它报成失败会让
// 操作者重试，而撤回每天只有 3 次。失败的投递在 callback_event 里标 failed，
// 用管理端回放补投。
//
// 取消信号被剥掉：操作者关掉页面不该让这条通知半途而废。
func (s *Service) emitAuditAction(ctx context.Context, appID, event string, auditID int64, at time.Time) {
	if s.d.Events == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)

	// ToUserName 填原始 ID。取不到时仍然发：下游还能用 X-Wxc-Appid 头认出账号。
	var userName string
	if p, err := s.d.Profiles.GetProfile(ctx, appID); err != nil {
		s.d.Logger.Warn("mpdev: 取账号原始 ID 失败，审核事件不带 ToUserName",
			"appid", appID, "event", event, "err", err)
	} else {
		userName = p.UserName
	}

	body, err := xml.Marshal(auditActionXML{
		ToUserName: cdata{Value: userName},
		CreateTime: at.Unix(),
		MsgType:    cdata{Value: "event"},
		Event:      cdata{Value: event},
		AuditID:    auditID,
	})
	if err != nil {
		s.d.Logger.Error("mpdev: 生成审核事件报文失败", "appid", appID, "event", event, "err", err)
		return
	}
	if err := s.d.Events.Emit(ctx, appID, body); err != nil {
		s.d.Logger.Error("mpdev: 审核事件下推失败，可在回调流水中回放",
			"appid", appID, "event", event, "audit_id", auditID, "err", err)
	}
}
