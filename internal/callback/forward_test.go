package callback_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
)

// capturingFallback 记下下推拿到的报文，按预置返回结果。
type capturingFallback struct {
	calls     int
	last      *callback.Message
	delivery  callback.Delivery
	err       error
	callOrder *[]string
}

func (f *capturingFallback) HandleWithReply(
	_ context.Context, m *callback.Message, d callback.Delivery,
) ([]byte, error) {
	f.calls++
	f.last = m
	f.delivery = d
	if f.callOrder != nil {
		*f.callOrder = append(*f.callOrder, "forward")
	}
	return []byte("<xml>ignored</xml>"), f.err
}

type orderedHandler struct {
	calls     int
	err       error
	callOrder *[]string
}

func (h *orderedHandler) Handle(context.Context, *callback.Message) error {
	h.calls++
	if h.callOrder != nil {
		*h.callOrder = append(*h.callOrder, "local")
	}
	return h.err
}

const auditSuccessXML = `<xml><ToUserName><![CDATA[gh_abc]]></ToUserName>` +
	`<FromUserName><![CDATA[o_sys]]></FromUserName>` +
	`<CreateTime>1755400000</CreateTime>` +
	`<MsgType><![CDATA[event]]></MsgType>` +
	`<Event><![CDATA[weapp_audit_success]]></Event>` +
	`<SuccTime>1755400000</SuccTime></xml>`

// 审核结果先本地处理，再原样下推；两步都成功才标 succeeded，且不给微信回包。
func TestProcessAuditResultHandlesLocallyThenForwards(t *testing.T) {
	repo := &recordingRepo{}
	p, c := newPipeline(t, repo)
	var order []string
	h := &orderedHandler{callOrder: &order}
	fb := &capturingFallback{callOrder: &order}
	p.RegisterEventAndForward(callback.EventWeappAuditSuccess, h)
	p.SetAuthorizerFallback(fb)

	res, err := p.Process(context.Background(), authorizerIncoming(t, c, testAppID, auditSuccessXML))
	if err != nil {
		t.Fatalf("Process() error = %v", err)
	}
	if res.Retriable || len(res.Reply) > 0 {
		t.Fatalf("Result = %+v, want 零值", res)
	}
	if strings.Join(order, ",") != "local,forward" {
		t.Fatalf("调用顺序 = %v, want local,forward", order)
	}
	if string(fb.last.Raw) != auditSuccessXML {
		t.Fatalf("下推报文不是解密后的原文: %s", fb.last.Raw)
	}
	if fb.delivery.EventID != repo.events[0].ID || fb.delivery.Attempt != callback.AttemptInitial {
		t.Fatalf("Delivery = %+v", fb.delivery)
	}
	if repo.markedStatus != callback.StatusSucceeded {
		t.Fatalf("markedStatus = %d, want succeeded", repo.markedStatus)
	}
}

func TestProcessAuditResultFailureCombinations(t *testing.T) {
	cases := []struct {
		name          string
		localErr      error
		fwdErr        error
		wantStatus    int8
		wantRetriable bool
		wantErrPart   string
	}{
		{"下推失败", nil, errHandlerBoom, callback.StatusFailed, true, "本地已处理；下推失败"},
		{"未配地址", nil, callback.Skip("授权方 x 未配置事件下推地址"), callback.StatusSkipped, false,
			"本地已处理；授权方 x 未配置事件下推地址"},
		{"本地失败仍下推", errHandlerBoom, nil, callback.StatusFailed, true, "本地处理失败（已下推）"},
		{"本地失败且未配地址", errHandlerBoom, callback.Skip("未配置"), callback.StatusFailed, true, "未下推：未配置"},
		{"两步都失败", errHandlerBoom, errors.New("下游 502"), callback.StatusFailed, true, "下推失败: 下游 502"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := &recordingRepo{}
			p, c := newPipeline(t, repo)
			h := &orderedHandler{err: tc.localErr}
			fb := &capturingFallback{err: tc.fwdErr}
			p.RegisterEventAndForward(callback.EventWeappAuditSuccess, h)
			p.SetAuthorizerFallback(fb)

			res, _ := p.Process(context.Background(), authorizerIncoming(t, c, testAppID, auditSuccessXML))
			if h.calls != 1 || fb.calls != 1 {
				t.Fatalf("local=%d forward=%d, want 各 1 次", h.calls, fb.calls)
			}
			if res.Retriable != tc.wantRetriable {
				t.Fatalf("Retriable = %v, want %v", res.Retriable, tc.wantRetriable)
			}
			if repo.markedStatus != tc.wantStatus {
				t.Fatalf("markedStatus = %d, want %d", repo.markedStatus, tc.wantStatus)
			}
			if !strings.Contains(repo.markedErr, tc.wantErrPart) {
				t.Fatalf("markedErr = %q, want 含 %q", repo.markedErr, tc.wantErrPart)
			}
		})
	}
}

// 只用 RegisterEvent 注册的事件不下推，行为与原来一致。
func TestProcessRegisterEventDoesNotForward(t *testing.T) {
	repo := &recordingRepo{}
	p, c := newPipeline(t, repo)
	fb := &capturingFallback{}
	p.RegisterEvent(callback.EventWeappAuditSuccess, &orderedHandler{})
	p.SetAuthorizerFallback(fb)

	if _, err := p.Process(context.Background(), authorizerIncoming(t, c, testAppID, auditSuccessXML)); err != nil {
		t.Fatalf("Process() error = %v", err)
	}
	if fb.calls != 0 {
		t.Fatalf("forward = %d, want 0", fb.calls)
	}
}

func TestReplayAuditResultHandlesAndForwards(t *testing.T) {
	p, c := newPipeline(t, &recordingRepo{})
	h := &orderedHandler{}
	fb := &capturingFallback{}
	p.RegisterEventAndForward(callback.EventWeappAuditSuccess, h)
	p.SetAuthorizerFallback(fb)
	enc, err := c.Encrypt([]byte(auditSuccessXML), testAppID)
	if err != nil {
		t.Fatal(err)
	}
	e := &callback.Event{ID: 7, Source: callback.SourceAuthorizer, RawEncrypted: enc, AuthorizerAppID: "wxauthorizer00001"}

	if err := p.ReplayEvent(context.Background(), e, nil); err != nil {
		t.Fatalf("ReplayEvent() error = %v", err)
	}
	if h.calls != 1 || fb.calls != 1 || fb.delivery.Attempt != callback.AttemptReplay {
		t.Fatalf("local=%d forward=%d attempt=%s", h.calls, fb.calls, fb.delivery.Attempt)
	}

	// 租户回放不改本地状态，只补投下游。
	tenant := int64(3)
	if err := p.ReplayEvent(context.Background(), e, &tenant); err != nil {
		t.Fatalf("租户 ReplayEvent() error = %v", err)
	}
	if h.calls != 1 || fb.calls != 2 {
		t.Fatalf("租户回放 local=%d forward=%d, want 1/2", h.calls, fb.calls)
	}

	// 回放没投出去要报出来。
	fb.err = callback.Skip("已停用")
	if err := p.ReplayEvent(context.Background(), e, nil); err == nil || !strings.Contains(err.Error(), "已停用") {
		t.Fatalf("ReplayEvent() error = %v, want 含跳过理由", err)
	}
}

const submitXML = `<xml><ToUserName><![CDATA[gh_abc]]></ToUserName>` +
	`<CreateTime>1796519174</CreateTime>` +
	`<MsgType><![CDATA[event]]></MsgType>` +
	`<Event><![CDATA[wxc_audit_submit]]></Event>` +
	`<AuditId>123456789</AuditId></xml>`

// Emit 落一行可回放的流水，再把报文原样下推。
func TestEmitPersistsAndForwards(t *testing.T) {
	repo := &recordingRepo{}
	p, c := newPipeline(t, repo)
	fb := &capturingFallback{}
	p.SetAuthorizerFallback(fb)

	if err := p.Emit(context.Background(), "wxauthorizer00001", []byte(submitXML)); err != nil {
		t.Fatalf("Emit() error = %v", err)
	}
	if len(repo.events) != 1 {
		t.Fatalf("落库 %d 行, want 1", len(repo.events))
	}
	ev := repo.events[0]
	if ev.Source != callback.SourceAuthorizer || ev.AuthorizerAppID != "wxauthorizer00001" || ev.MsgType != "event" {
		t.Fatalf("流水行 = %+v", ev)
	}
	const wantKey = "wevt:wxc_audit_submit:gh_abc::1796519174:123456789"
	if ev.IdempotencyKey != wantKey || fb.delivery.IdempotencyKey != wantKey {
		t.Fatalf("幂等键 = %q / %q, want %q", ev.IdempotencyKey, fb.delivery.IdempotencyKey, wantKey)
	}
	// raw_encrypted 必须能被回放路径解开，且 AppId 是服务商自己。
	plain, appID, err := c.Decrypt(ev.RawEncrypted)
	if err != nil || appID != testAppID || string(plain) != submitXML {
		t.Fatalf("Decrypt = %q, %q, %v", plain, appID, err)
	}
	if string(fb.last.Raw) != submitXML || fb.last.AuthorizerAppid != "wxauthorizer00001" {
		t.Fatalf("下推报文 = %s, appid = %s", fb.last.Raw, fb.last.AuthorizerAppid)
	}
	if fb.delivery.EventID != ev.ID || repo.markedStatus != callback.StatusSucceeded {
		t.Fatalf("delivery=%+v status=%d", fb.delivery, repo.markedStatus)
	}

	// 回放同一行：路由不在处理器表里，落到兜底转发器补投。
	if err := p.ReplayEvent(context.Background(), ev, nil); err != nil {
		t.Fatalf("ReplayEvent() error = %v", err)
	}
	if fb.calls != 2 || fb.delivery.Attempt != callback.AttemptReplay {
		t.Fatalf("回放 forward=%d attempt=%s", fb.calls, fb.delivery.Attempt)
	}
}

func TestEmitFailureAndSkipAreRecorded(t *testing.T) {
	repo := &recordingRepo{}
	p, _ := newPipeline(t, repo)
	fb := &capturingFallback{err: errHandlerBoom}
	p.SetAuthorizerFallback(fb)

	err := p.Emit(context.Background(), "wxauthorizer00001", []byte(submitXML))
	if !errors.Is(err, errHandlerBoom) {
		t.Fatalf("Emit() error = %v, want 下推失败", err)
	}
	if repo.markedStatus != callback.StatusFailed || !strings.Contains(repo.markedErr, "boom") {
		t.Fatalf("status=%d err=%q", repo.markedStatus, repo.markedErr)
	}

	fb.err = callback.Skip("授权方 x 未配置事件下推地址")
	if err := p.Emit(context.Background(), "wxauthorizer00001", []byte(submitXML)); err != nil {
		t.Fatalf("Emit() error = %v, want nil（跳过不是错误）", err)
	}
	if repo.markedStatus != callback.StatusSkipped || repo.markedErr != "授权方 x 未配置事件下推地址" {
		t.Fatalf("status=%d err=%q", repo.markedStatus, repo.markedErr)
	}
}

func TestEmitRejectsNonEvent(t *testing.T) {
	p, _ := newPipeline(t, &recordingRepo{})
	p.SetAuthorizerFallback(&capturingFallback{})
	if err := p.Emit(context.Background(), "wxauthorizer00001", []byte(textMsgXML)); err == nil {
		t.Fatal("Emit(文本消息) error = nil, want 拒绝")
	}
	if err := p.Emit(context.Background(), "", []byte(submitXML)); err == nil {
		t.Fatal("Emit(空 appid) error = nil, want 拒绝")
	}
}
