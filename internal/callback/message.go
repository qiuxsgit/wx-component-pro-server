package callback

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// envelope 是回调外层信封：只有 AppId 与密文。
type envelope struct {
	XMLName xml.Name `xml:"xml"`
	AppID   string   `xml:"AppId"`
	Encrypt string   `xml:"Encrypt"`
}

// Message 是解密后的报文。字段覆盖服务商事件与授权方消息的公共部分，
// 未列出的字段由 Raw 保留原文，不丢信息。
type Message struct {
	AppID                 string `xml:"AppId"`
	CreateTime            int64  `xml:"CreateTime"`
	InfoType              string `xml:"InfoType"`
	MsgType               string `xml:"MsgType"`
	MsgID                 string `xml:"MsgId"`
	Content               string `xml:"Content" json:",omitempty"`
	EventKey              string `xml:"EventKey" json:",omitempty"`
	FromUserName          string `xml:"FromUserName"`
	ToUserName            string `xml:"ToUserName"`
	ComponentVerifyTicket string `xml:"ComponentVerifyTicket"`
	AuthorizerAppid       string `xml:"AuthorizerAppid"`
	AuthorizationCode     string `xml:"AuthorizationCode"`

	// Event 是授权方消息里的事件名。
	//
	// [重要] 服务商全局事件用 InfoType 分类，**授权方事件用 MsgType=event + Event**
	// —— 代码审核结果（weapp_audit_success / weapp_audit_fail / weapp_audit_delay）
	// 走的是后者，InfoType 是空的。路由必须两者都看，见 routingKey()。
	Event string `xml:"Event"`

	MassMsgID     string `xml:"MsgID" json:",omitempty"`
	MassStatus    string `xml:"Status" json:",omitempty"`
	PublishJobID  string `xml:"PublishEventInfo>publish_id"`
	PublishStatus string `xml:"PublishEventInfo>publish_status"`

	// 以下四个字段只出现在代码审核结果推送里。
	SuccTime   int64  `xml:"SuccTime"`
	FailTime   int64  `xml:"FailTime"`
	DelayTime  int64  `xml:"DelayTime"`
	Reason     string `xml:"Reason"`
	ScreenShot string `xml:"ScreenShot"`

	// AuditID 只出现在本服务自己生成的审核动作事件里（wxc_audit_submit /
	// wxc_audit_withdraw，见 Pipeline.Emit）。微信的审核结果推送不带它。
	AuditID int64 `xml:"AuditId"`

	Raw []byte `xml:"-"`
}

// eventKeyPrefix 把 Event 名与 InfoType 名分开，避免两个命名空间撞车。
const eventKeyPrefix = "event:"

const EventPublishJobFinish = "PUBLISHJOBFINISH"
const EventMassSendJobFinish = "MASSSENDJOBFINISH"

// routingKey 返回该报文用于查处理器的键。
//
// 服务商全局事件（ticket、授权三兄弟）按 InfoType 分；授权方事件没有 InfoType，
// 按 "event:<Event>" 分。两者共用一张处理器表，键空间靠前缀隔开。
func (m *Message) routingKey() string {
	if m.InfoType != "" {
		return m.InfoType
	}
	if m.Event != "" {
		return eventKeyPrefix + m.Event
	}
	return ""
}

// parseEnvelope 解析外层信封。
func parseEnvelope(body []byte) (*envelope, error) {
	var e envelope
	if err := xml.Unmarshal(body, &e); err != nil {
		return nil, fmt.Errorf("callback: 解析外层信封: %w", err)
	}
	if e.Encrypt == "" {
		return nil, fmt.Errorf("callback: 外层信封缺少 Encrypt")
	}
	return &e, nil
}

// parseMessage 解析解密后的报文。
func parseMessage(plain []byte) (*Message, error) {
	var m Message
	if bytes.HasPrefix(bytes.TrimSpace(plain), []byte("{")) {
		// 单办备案结果的官方示例是 JSON。只接受该事件，不把其他 JSON 送入原有路由。
		var n struct {
			AppId, InfoType string
			CreateTime      int64
		}
		if err := json.Unmarshal(plain, &n); err != nil || n.InfoType != "notify_apply_icpfiling_result" {
			return nil, fmt.Errorf("callback: 无效备案通知")
		}
		m.AppID, m.InfoType, m.CreateTime = n.AppId, n.InfoType, n.CreateTime
	} else if err := xml.Unmarshal(plain, &m); err != nil {
		return nil, fmt.Errorf("callback: 解析报文: %w", err)
	}
	m.Raw = plain
	return &m, nil
}

// idempotencyKeyMaxLen 对应 callback_event.idempotency_key 列宽 VARCHAR(128)。
const idempotencyKeyMaxLen = 128

// idempotencyKey 构造幂等键：
// 有 MsgId 用 MsgId；ticket 推送没有 MsgId，用 createTime；
// 其余事件（授权/更新授权/取消授权）用 InfoType + appid + AuthorizerAppid + fromUser + createTime 组合。
//
// [重要] default 分支必须带上 InfoType 与 AuthorizerAppid，不能只按 AppID 分：
// authorized/updateauthorized/unauthorized 三类事件报文里根本没有 FromUserName，
// AppId 又恒为服务商自己的 appid ——键会退化成 "evt:<服务商appid>::<createTime>"，
// 秒级时间戳成了唯一区分维度，同秒到达的两个不同授权方的事件会撞同一个键。
// uk_callback_idem 是永久唯一索引，撞键的第二条被静默跳过、永远不会再处理：
// 对授权事件而言，丢一条 = 该授权方的 refresh_token 永远拿不到（微信不提供查
// refresh_token 的接口），只能让商户重新授权。所以纳入 AuthorizerAppid（区分授权方）
// 与 InfoType（区分同一 AuthorizerAppid 下 authorized 与 updateauthorized 不应互相打
// 幂等）是必须的，不是"顺手加字段"。
func (m *Message) idempotencyKey() string {
	// 新通知的账号、任务号和阶段在不同的小写字段，同秒可能同时变化。
	switch m.InfoType {
	case "notify_third_fasteregister":
		sum := sha256.Sum256(m.Raw)
		return "registration:" + hex.EncodeToString(sum[:])
	case "notify_3rd_wxa_auth", "notify_3rd_wxa_wxverify", "notify_3rd_wxa_auth_and_icp", "notify_icpfiling_verify_result", "notify_apply_icpfiling_result":
		sum := sha256.Sum256(m.Raw)
		key := "filing:" + hex.EncodeToString(sum[:])
		if m.CreateTime == 0 {
			key += ":" + strconv.FormatInt(time.Now().Unix()/300, 10)
		}
		return key
	}
	var key string
	switch {
	case m.InfoType == "" && m.Event == EventMassSendJobFinish && (m.MassMsgID != "" || m.MsgID != ""):
		id := m.MassMsgID
		if id == "" {
			id = m.MsgID
		}
		key = "mass:" + m.AuthorizerAppid + ":" + m.ToUserName + ":" + id + ":" + m.MassStatus
	case m.MsgID != "":
		key = "msg:" + m.MsgID
	case m.InfoType == InfoTypeComponentVerifyTicket:
		key = "ticket:" + strconv.FormatInt(m.CreateTime, 10)
	case m.InfoType == "" && m.Event == EventPublishJobFinish && m.PublishJobID != "":
		key = "publish:" + m.AuthorizerAppid + ":" + m.ToUserName + ":" + m.PublishJobID + ":" + m.PublishStatus
	case m.InfoType == "" && m.Event != "":
		// 授权方事件（代码审核结果）没有 MsgId、没有 InfoType、没有 AuthorizerAppid，
		// 落到 default 分支会退化成 "evt::::<openid>:<秒级时间戳>"——
		// 同一秒内两个小程序的审核结果就会撞键，第二条被永久静默跳过。
		// ToUserName 是小程序的原始 ID，是这类报文里唯一稳定的账号维度。
		// 单开一个 wevt: 前缀而不是改 default，是为了让已有三类事件的键**逐字节不变**：
		// uk_callback_idem 是永久唯一索引，改格式等于让历史键全部失效。
		key = "wevt:" + m.Event + ":" + m.ToUserName + ":" + m.FromUserName + ":" +
			strconv.FormatInt(m.CreateTime, 10)
		// 同一粉丝同秒点击不同菜单或扫不同二维码，各自都应匹配规则或下推。
		// 散列后再进幂等键，避免将任意事件值放进日志或 HTTP 头。
		if m.EventKey != "" && (strings.EqualFold(m.Event, "CLICK") || strings.EqualFold(m.Event, "SCAN")) {
			sum := sha256.Sum256([]byte(key + ":" + m.EventKey))
			return "evth:" + hex.EncodeToString(sum[:])
		}
		// 自生成的审核动作事件没有 FromUserName，同一秒内两次提审只能靠 AuditId 区分。
		// 微信报文不带 AuditId，所以已有的键逐字节不变。
		if m.AuditID != 0 {
			key += ":" + strconv.FormatInt(m.AuditID, 10)
		}
	default:
		key = "evt:" + m.InfoType + ":" + m.AppID + ":" + m.AuthorizerAppid + ":" +
			m.FromUserName + ":" + strconv.FormatInt(m.CreateTime, 10)
	}
	return capIdempotencyKey(key)
}

// capIdempotencyKey 防止拼接出的键超过列宽在严格模式下 INSERT 失败：
// 超长时退化为其 SHA-256 十六进制摘要（加 evth: 前缀标明来源），
// 摘要长度恒定（69 字符）且对相同输入稳定可复现。
func capIdempotencyKey(key string) string {
	if len(key) <= idempotencyKeyMaxLen {
		return key
	}
	sum := sha256.Sum256([]byte(key))
	return "evth:" + hex.EncodeToString(sum[:])
}

// payloadJSON 把报文转成 JSON 落库。
// 全量落值（含 ticket 等凭据）是明确的产品决定：完整流水支撑审计与重放。
func (m *Message) payloadJSON() ([]byte, error) {
	b, err := json.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("callback: 序列化 payload: %w", err)
	}
	return b, nil
}
