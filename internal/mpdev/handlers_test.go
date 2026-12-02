package mpdev_test

import (
	"context"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpversion"
)

func TestAuditSuccessHandlerMovesRowToAuditOK(t *testing.T) {
	ctx := context.Background()
	vs := &fakeVersions{}
	_ = vs.Insert(ctx, &mpversion.Version{
		AuthorizerAppID: testAppID, Stage: mpversion.StageAuditing, AuditID: 11, UserVersion: "1.0",
	})
	h := mpdev.NewAuditSuccessHandler(newService(t, &fakeWx{}, vs), discardLogger())

	err := h.Handle(ctx, &callback.Message{
		MsgType: "event", Event: callback.EventWeappAuditSuccess,
		AuthorizerAppid: testAppID, SuccTime: 1700000000,
	})
	if err != nil {
		t.Fatalf("Handle() error = %v", err)
	}
	if vs.rows[0].Stage != mpversion.StageAuditOK {
		t.Errorf("stage = %s, want audit_ok", vs.rows[0].Stage)
	}
	// 用事件自带的时间戳，重放历史事件时时间才对。
	if vs.rows[0].AuditedAt == nil || vs.rows[0].AuditedAt.Unix() != 1700000000 {
		t.Errorf("audited_at = %v", vs.rows[0].AuditedAt)
	}
}

// 驳回原因直接落进版本行，不必点进审核记录页才看得到（设计 §8）。
func TestAuditFailHandlerStoresReasonAndScreenshot(t *testing.T) {
	ctx := context.Background()
	vs := &fakeVersions{}
	_ = vs.Insert(ctx, &mpversion.Version{
		AuthorizerAppID: testAppID, Stage: mpversion.StageAuditing, AuditID: 12,
	})
	h := mpdev.NewAuditFailHandler(newService(t, &fakeWx{}, vs), discardLogger())

	err := h.Handle(ctx, &callback.Message{
		MsgType: "event", Event: callback.EventWeappAuditFail,
		AuthorizerAppid: testAppID, FailTime: 1700000001,
		Reason: "涉及未取得资质的内容", ScreenShot: "m1|m2",
	})
	if err != nil {
		t.Fatalf("Handle() error = %v", err)
	}
	got := vs.rows[0]
	if got.Stage != mpversion.StageAuditFail || got.AuditReason != "涉及未取得资质的内容" ||
		got.AuditScreenshot != "m1|m2" {
		t.Errorf("row = %+v", got)
	}
}

// 报文体里没有 appid，管线从 URL 补。补不上就必须显式报错 ——
// 静默成功会让人以为审核结果已经记上了。
func TestAuditHandlerRequiresAppID(t *testing.T) {
	h := mpdev.NewAuditSuccessHandler(newService(t, &fakeWx{}, &fakeVersions{}), discardLogger())

	err := h.Handle(context.Background(), &callback.Message{
		MsgType: "event", Event: callback.EventWeappAuditSuccess,
	})
	mustErrIs(t, err, mpdev.ErrMissingAppID)
}

// 审核可能是在微信开发者工具里提交的，本地没有 commit 记录。
// 补占位行，把这个事实留在审核记录里。
func TestAuditHandlerInsertsPlaceholderWhenNoLocalAudit(t *testing.T) {
	vs := &fakeVersions{}
	h := mpdev.NewAuditSuccessHandler(newService(t, &fakeWx{}, vs), discardLogger())

	err := h.Handle(context.Background(), &callback.Message{
		MsgType: "event", Event: callback.EventWeappAuditSuccess,
		AuthorizerAppid: testAppID, SuccTime: 1700000002,
	})
	if err != nil {
		t.Fatalf("Handle() error = %v", err)
	}
	if len(vs.rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(vs.rows))
	}
	if vs.rows[0].Stage != mpversion.StageAuditOK || vs.rows[0].Note == "" {
		t.Errorf("placeholder = %+v", vs.rows[0])
	}
}

// 延后不是终态，只留备注，stage 不动。
func TestAuditDelayHandlerOnlyAppendsNote(t *testing.T) {
	ctx := context.Background()
	vs := &fakeVersions{}
	_ = vs.Insert(ctx, &mpversion.Version{
		AuthorizerAppID: testAppID, Stage: mpversion.StageAuditing, AuditID: 13,
	})
	h := mpdev.NewAuditDelayHandler(newService(t, &fakeWx{}, vs), discardLogger())

	err := h.Handle(ctx, &callback.Message{
		MsgType: "event", Event: callback.EventWeappAuditDelay,
		AuthorizerAppid: testAppID, DelayTime: 1700000003,
	})
	if err != nil {
		t.Fatalf("Handle() error = %v", err)
	}
	if vs.rows[0].Stage != mpversion.StageAuditing {
		t.Errorf("stage = %s，延后不该改 stage", vs.rows[0].Stage)
	}
	if vs.rows[0].Note == "" {
		t.Error("延后没有留下备注")
	}
}
