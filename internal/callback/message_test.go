package callback

import (
	"strings"
	"testing"
)

func TestRegistrationNoticesInSameSecond(t *testing.T) {
	a := Message{AppID: "provider", InfoType: "notify_third_fasteregister", CreateTime: 100, Raw: []byte("<xml><appid>wxa</appid></xml>")}
	b := a
	b.Raw = []byte("<xml><appid>wxb</appid></xml>")
	if a.idempotencyKey() == b.idempotencyKey() || strings.Contains(a.idempotencyKey(), "wxa") {
		t.Fatal("registration events must be distinct without exposing identifiers")
	}
}

// 本文件用内部包（package callback）白盒测试未导出的 idempotencyKey，
// 覆盖 I-5：授权事件报文没有 FromUserName，AppId 又恒为服务商自己的 appid，
// 键必须纳入 InfoType 与 AuthorizerAppid 才能区分不同事件。

// TestIdempotencyKeyDistinguishesAuthorizerAppid 验证同秒、同服务商 appid 但
// 不同 AuthorizerAppid 的两个授权事件产生不同的幂等键——否则 uk_callback_idem
// 这个永久唯一索引会把其中一个授权方的事件永久丢弃。
func TestIdempotencyKeyDistinguishesAuthorizerAppid(t *testing.T) {
	a := &Message{
		AppID:      "wxcomponentappid",
		InfoType:   InfoTypeAuthorized,
		CreateTime: 1700000000,
	}
	b := &Message{
		AppID:      "wxcomponentappid",
		InfoType:   InfoTypeAuthorized,
		CreateTime: 1700000000,
	}
	a.AuthorizerAppid = "wxauthorizerone"
	b.AuthorizerAppid = "wxauthorizertwo"

	ka, kb := a.idempotencyKey(), b.idempotencyKey()
	if ka == kb {
		t.Fatalf("不同 AuthorizerAppid 产生了相同的幂等键: %q", ka)
	}
}

// TestIdempotencyKeyDistinguishesInfoType 验证同一 AuthorizerAppid 的 authorized
// 与 updateauthorized 产生不同的键。
func TestIdempotencyKeyDistinguishesInfoType(t *testing.T) {
	authorized := &Message{
		AppID:           "wxcomponentappid",
		AuthorizerAppid: "wxauthorizerone",
		CreateTime:      1700000000,
		InfoType:        InfoTypeAuthorized,
	}
	updated := &Message{
		AppID:           "wxcomponentappid",
		AuthorizerAppid: "wxauthorizerone",
		CreateTime:      1700000000,
		InfoType:        InfoTypeUpdateAuthorized,
	}

	ka, kb := authorized.idempotencyKey(), updated.idempotencyKey()
	if ka == kb {
		t.Fatalf("authorized 与 updateauthorized 产生了相同的幂等键: %q", ka)
	}
}

// TestIdempotencyKeyCapsOversizedInput 验证超长输入产生的键不超过 128 字符
// （callback_event.idempotency_key 列宽 VARCHAR(128)）且仍然稳定可复现。
func TestIdempotencyKeyCapsOversizedInput(t *testing.T) {
	m := &Message{
		AppID:           strings.Repeat("a", 100),
		AuthorizerAppid: strings.Repeat("b", 100),
		FromUserName:    strings.Repeat("c", 100),
		InfoType:        InfoTypeAuthorized,
		CreateTime:      1700000000,
	}

	k1 := m.idempotencyKey()
	k2 := m.idempotencyKey()

	if len(k1) > idempotencyKeyMaxLen {
		t.Fatalf("键长 = %d, want <= %d", len(k1), idempotencyKeyMaxLen)
	}
	if k1 != k2 {
		t.Fatalf("同一输入两次求键不一致: %q != %q（want 可复现）", k1, k2)
	}
	if !strings.HasPrefix(k1, "evth:") {
		t.Fatalf("超长键 = %q, want 带 evth: 前缀的摘要", k1)
	}
}

func TestPublishCallbacksDistinguishSameSecondJobs(t *testing.T) {
	before := `<xml><CreateTime>1700000000</CreateTime><ToUserName>gh_same</ToUserName><FromUserName>mphelper</FromUserName><Event>PUBLISHJOBFINISH</Event><PublishEventInfo><publish_id>123</publish_id><publish_status>0</publish_status></PublishEventInfo></xml>`
	after := strings.Replace(before, "123", "124", 1)
	first, err := parseMessage([]byte(before))
	if err != nil {
		t.Fatal(err)
	}
	second, err := parseMessage([]byte(after))
	if err != nil {
		t.Fatal(err)
	}
	if first.idempotencyKey() == second.idempotencyKey() {
		t.Fatal("same-second publications collide")
	}
}

func TestMassResultIdempotency(t *testing.T) {
	key := func(app, tag, id, status string) string {
		m, err := parseMessage([]byte("<xml><MsgType>event</MsgType><Event>MASSSENDJOBFINISH</Event><" + tag + ">" + id + "</" + tag + "><Status>" + status + "</Status></xml>"))
		if err != nil {
			t.Fatal(err)
		}
		m.AuthorizerAppid = app
		return m.idempotencyKey()
	}
	a := key("wx_a", "MsgID", "123", "send success")
	if a != key("wx_a", "MsgId", "123", "send success") || a == key("wx_a", "MsgID", "124", "send success") || a == key("wx_b", "MsgID", "123", "send success") || a == key("wx_a", "MsgID", "123", "send fail") {
		t.Fatal(a)
	}
}

func TestFilingNoticeIdempotency(t *testing.T) {
	var previous string
	for _, raw := range []string{
		`{"InfoType":"notify_apply_icpfiling_result","AppId":"platform","authorizer_appid":"wx","CreateTime":10,"beian_status":3}`,
		`<xml><InfoType>notify_3rd_wxa_auth</InfoType><CreateTime>10</CreateTime><appid>wx</appid><task_status>0</task_status></xml>`,
		`<xml><InfoType>notify_3rd_wxa_auth</InfoType><CreateTime>10</CreateTime><appid>wx</appid><task_status>9</task_status></xml>`,
	} {
		m, err := parseMessage([]byte(raw))
		again, parseErr := parseMessage([]byte(raw))
		if err != nil || parseErr != nil || m.idempotencyKey() == previous || m.idempotencyKey() != again.idempotencyKey() {
			t.Fatal("wrong notice key", err)
		}
		previous = m.idempotencyKey()
	}
}
