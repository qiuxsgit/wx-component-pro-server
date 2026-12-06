package mpdev_test

import (
	"context"
	"encoding/xml"
	"errors"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpversion"
)

type emitted struct {
	appID string
	body  []byte
	ctx   context.Context
}

// fakeSink 记下 Emit 的调用。
type fakeSink struct {
	calls []emitted
	err   error
}

func (f *fakeSink) Emit(ctx context.Context, appID string, body []byte) error {
	f.calls = append(f.calls, emitted{appID: appID, body: body, ctx: ctx})
	return f.err
}

type namedProfiles struct{ err error }

func (p namedProfiles) GetProfile(_ context.Context, appID string) (*authorizer.Profile, error) {
	if p.err != nil {
		return nil, p.err
	}
	return &authorizer.Profile{AppID: appID, AccountType: 2, UserName: "gh_3cbeaf844ef2"}, nil
}

func newEventService(wx *fakeWx, vs *fakeVersions, sink *fakeSink, profiles mpdev.ProfileStore) *mpdev.Service {
	return mpdev.NewService(mpdev.Deps{
		Wx:             wx,
		ComponentToken: fakeToken{value: "comp-token"},
		AuthToken:      fakeAuthToken{value: "auth-token"},
		Versions:       vs,
		Profiles:       profiles,
		Events:         sink,
		Logger:         discardLogger(),
	})
}

type auditActionBody struct {
	ToUserName   string `xml:"ToUserName"`
	FromUserName *string
	CreateTime   int64  `xml:"CreateTime"`
	MsgType      string `xml:"MsgType"`
	Event        string `xml:"Event"`
	AuditID      int64  `xml:"AuditId"`
}

func decodeAction(t *testing.T, body []byte) auditActionBody {
	t.Helper()
	var b auditActionBody
	if err := xml.Unmarshal(body, &b); err != nil {
		t.Fatalf("报文不是合法 XML: %v\n%s", err, body)
	}
	return b
}

func TestSubmitAuditEmitsSubmitEvent(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	vs := &fakeVersions{}
	_ = vs.Insert(ctx, &mpversion.Version{AuthorizerAppID: testAppID, Stage: mpversion.StageCommitted})
	sink := &fakeSink{}
	svc := newEventService(&fakeWx{auditID: 123456789}, vs, sink, namedProfiles{})

	before := time.Now().Unix()
	if _, err := svc.SubmitAudit(ctx, testAppID, mpdev.AuditInput{}); err != nil {
		t.Fatalf("SubmitAudit() error = %v", err)
	}
	if len(sink.calls) != 1 || sink.calls[0].appID != testAppID {
		t.Fatalf("Emit 调用 = %+v", sink.calls)
	}
	got := decodeAction(t, sink.calls[0].body)
	if got.ToUserName != "gh_3cbeaf844ef2" || got.MsgType != "event" ||
		got.Event != callback.EventWxcAuditSubmit || got.AuditID != 123456789 {
		t.Fatalf("报文 = %+v", got)
	}
	if got.CreateTime < before || got.CreateTime > time.Now().Unix() {
		t.Fatalf("CreateTime = %d, want 调微信成功时的秒级时间", got.CreateTime)
	}
	if got.FromUserName != nil {
		t.Fatal("报文不该带 FromUserName")
	}
	// 请求被取消不该打断通知。
	cancel()
	if sink.calls[0].ctx.Err() != nil {
		t.Fatal("Emit 拿到的 ctx 跟着请求被取消了")
	}
}

// 微信侧已经成功：下推失败不能把提审报成失败。
func TestSubmitAuditSucceedsWhenEmitFails(t *testing.T) {
	vs := &fakeVersions{}
	_ = vs.Insert(context.Background(), &mpversion.Version{AuthorizerAppID: testAppID, Stage: mpversion.StageCommitted})
	sink := &fakeSink{err: errors.New("下游 502")}
	svc := newEventService(&fakeWx{auditID: 1}, vs, sink, namedProfiles{})

	v, err := svc.SubmitAudit(context.Background(), testAppID, mpdev.AuditInput{})
	if err != nil || v.Stage != mpversion.StageAuditing {
		t.Fatalf("SubmitAudit() = %+v, %v", v, err)
	}
}

func TestSubmitAuditDoesNotEmitWhenWeixinFails(t *testing.T) {
	vs := &fakeVersions{}
	_ = vs.Insert(context.Background(), &mpversion.Version{AuthorizerAppID: testAppID, Stage: mpversion.StageCommitted})
	sink := &fakeSink{}
	svc := newEventService(&fakeWx{auditErr: errors.New("85009")}, vs, sink, namedProfiles{})

	if _, err := svc.SubmitAudit(context.Background(), testAppID, mpdev.AuditInput{}); err == nil {
		t.Fatal("SubmitAudit() error = nil")
	}
	if len(sink.calls) != 0 {
		t.Fatalf("微信失败仍发了 %d 条事件", len(sink.calls))
	}
}

func TestWithdrawAuditEmitsWithdrawEvent(t *testing.T) {
	vs := &fakeVersions{}
	_ = vs.Insert(context.Background(), &mpversion.Version{
		AuthorizerAppID: testAppID, Stage: mpversion.StageAuditing, AuditID: 42,
	})
	sink := &fakeSink{}
	// 取不到原始 ID 也照发，ToUserName 留空。
	svc := newEventService(&fakeWx{}, vs, sink, namedProfiles{err: authorizer.ErrNotFound})

	if _, err := svc.WithdrawAudit(context.Background(), testAppID); err != nil {
		t.Fatalf("WithdrawAudit() error = %v", err)
	}
	if len(sink.calls) != 1 {
		t.Fatalf("Emit 调用 %d 次, want 1", len(sink.calls))
	}
	got := decodeAction(t, sink.calls[0].body)
	if got.Event != callback.EventWxcAuditWithdraw || got.AuditID != 42 || got.ToUserName != "" {
		t.Fatalf("报文 = %+v", got)
	}
}

func TestWithdrawAuditDoesNotEmitWhenWeixinFails(t *testing.T) {
	vs := &fakeVersions{}
	_ = vs.Insert(context.Background(), &mpversion.Version{
		AuthorizerAppID: testAppID, Stage: mpversion.StageAuditing, AuditID: 42,
	})
	sink := &fakeSink{}
	svc := newEventService(&fakeWx{undoErr: errors.New("87013")}, vs, sink, namedProfiles{})

	if _, err := svc.WithdrawAudit(context.Background(), testAppID); err == nil {
		t.Fatal("WithdrawAudit() error = nil")
	}
	if len(sink.calls) != 0 {
		t.Fatalf("微信失败仍发了 %d 条事件", len(sink.calls))
	}
}
