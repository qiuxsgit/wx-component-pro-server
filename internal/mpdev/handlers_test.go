package mpdev_test

import (
	"context"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpversion"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func TestAuditSuccessHandlerMovesRowToAuditOK(t *testing.T) {
	ctx := context.Background()
	vs := &fakeVersions{}
	_ = vs.Insert(ctx, &mpversion.Version{
		AuthorizerAppID: testAppID, Stage: mpversion.StageAuditing, AuditID: 11, UserVersion: "1.0",
	})
	wx := &fakeWx{latestErr: context.DeadlineExceeded}
	h := mpdev.NewAuditSuccessHandler(newService(t, wx, vs), discardLogger())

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
	if wx.latestCalls != 0 || wx.releaseCalls != 0 {
		t.Errorf("关闭自动发布时查询审核 %d 次，发布 %d 次", wx.latestCalls, wx.releaseCalls)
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
	h := mpdev.NewAuditFailHandler(newService(t, &fakeWx{latestAudit: &wxopen.AuditStatus{AuditID: 12, Status: wxopen.AuditStatusRejected}}, vs), discardLogger())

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
	h := mpdev.NewAuditSuccessHandler(newService(t, &fakeWx{latestAudit: &wxopen.AuditStatus{AuditID: 123, Status: wxopen.AuditStatusSuccess}}, vs), discardLogger())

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

// 下推失败会让微信重推、管理员回放，同一条结果会再来一次：
// 不能把已记过的结果再套到别的行上，也不能补出假的占位行。
func TestAuditResultHandlerIsIdempotent(t *testing.T) {
	for _, tc := range []struct {
		name  string
		h     func(*mpdev.Service) callback.Handler
		msg   callback.Message
		stage string
	}{
		{"通过", func(s *mpdev.Service) callback.Handler { return mpdev.NewAuditSuccessHandler(s, discardLogger()) },
			callback.Message{Event: callback.EventWeappAuditSuccess, SuccTime: 1700000010}, mpversion.StageAuditOK},
		{"驳回", func(s *mpdev.Service) callback.Handler { return mpdev.NewAuditFailHandler(s, discardLogger()) },
			callback.Message{Event: callback.EventWeappAuditFail, FailTime: 1700000011, Reason: "r"}, mpversion.StageAuditFail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			vs := &fakeVersions{}
			_ = vs.Insert(ctx, &mpversion.Version{
				AuthorizerAppID: testAppID, Stage: mpversion.StageAuditing, AuditID: 21,
			})
			status := wxopen.AuditStatusSuccess
			if tc.stage == mpversion.StageAuditFail {
				status = wxopen.AuditStatusRejected
			}
			h := tc.h(newService(t, &fakeWx{latestAudit: &wxopen.AuditStatus{AuditID: 21, Status: status}}, vs))
			m := tc.msg
			m.MsgType, m.AuthorizerAppid = "event", testAppID

			for i := 0; i < 2; i++ {
				if err := h.Handle(ctx, &m); err != nil {
					t.Fatalf("第 %d 次 Handle() error = %v", i+1, err)
				}
			}
			if len(vs.rows) != 1 || vs.rows[0].Stage != tc.stage {
				t.Fatalf("rows = %d, stage = %s", len(vs.rows), vs.rows[0].Stage)
			}

			// 已发布之后再来一次同一条结果，也不能改动后来的审核。
			vs.rows[0].Stage = mpversion.StageReleased
			_ = vs.Insert(ctx, &mpversion.Version{
				AuthorizerAppID: testAppID, Stage: mpversion.StageAuditing, AuditID: 22,
			})
			if err := h.Handle(ctx, &m); err != nil {
				t.Fatalf("Handle() error = %v", err)
			}
			if vs.rows[1].Stage != mpversion.StageAuditing {
				t.Fatalf("旧结果被套到了新审核上: %+v", vs.rows[1])
			}
		})
	}
}

func TestAuditDelayHandlerIsIdempotent(t *testing.T) {
	ctx := context.Background()
	vs := &fakeVersions{}
	_ = vs.Insert(ctx, &mpversion.Version{
		AuthorizerAppID: testAppID, Stage: mpversion.StageAuditing, AuditID: 14,
	})
	h := mpdev.NewAuditDelayHandler(newService(t, &fakeWx{}, vs), discardLogger())
	m := &callback.Message{
		MsgType: "event", Event: callback.EventWeappAuditDelay,
		AuthorizerAppid: testAppID, DelayTime: 1700000004,
	}
	if err := h.Handle(ctx, m); err != nil {
		t.Fatal(err)
	}
	first := vs.rows[0].Note
	if err := h.Handle(ctx, m); err != nil {
		t.Fatal(err)
	}
	if vs.rows[0].Note != first {
		t.Fatalf("备注重复追加: %q", vs.rows[0].Note)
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
