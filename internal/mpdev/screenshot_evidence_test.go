package mpdev_test

import (
	"context"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpversion"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func TestScreenshotSubmitEvidence(t *testing.T) {
	before := mpversion.ScreenshotBinding{TenantID: 7, BoundAt: time.Unix(100, 0)}
	for _, tc := range []struct {
		name  string
		after mpversion.ScreenshotBinding
		err   error
		want  bool
	}{
		{"同一绑定", before, nil, true},
		{"换绑", mpversion.ScreenshotBinding{TenantID: 7, BoundAt: time.Unix(101, 0)}, nil, false},
		{"解绑", mpversion.ScreenshotBinding{}, nil, false},
		{"归属核验失败不阻塞提审", before, context.DeadlineExceeded, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &fakeVersions{}
			v := &mpversion.Version{AuthorizerAppID: testAppID, Stage: mpversion.StageAuditFail, AuditID: 1,
				AuditEvidence: mpversion.AuditEvidence{AuditEvidenceID: 1, AuditTenantID: 7, AuditBoundAt: &before.BoundAt, AuditSubmittedAt: 105}}
			if err := store.Insert(t.Context(), v); err != nil {
				t.Fatal(err)
			}
			calls := 0
			wx := &fakeWx{auditID: 2, latestAudit: &wxopen.AuditStatus{AuditID: 2, Status: wxopen.AuditStatusRejected, ScreenShot: "verified"}}
			svc := mpdev.NewService(mpdev.Deps{Versions: store, AuthToken: fakeAuthToken{value: "token"}, Wx: wx, Profiles: &fakeProfiles{accountType: 2}, Logger: discardLogger(),
				ScreenshotBinding: func(_ context.Context, appID string) (mpversion.ScreenshotBinding, error) {
					if appID != testAppID {
						t.Fatalf("错误账号 %q", appID)
					}
					calls++
					if calls == 1 {
						return before, nil
					}
					return tc.after, tc.err
				},
			})
			started := time.Now().Unix()
			if _, err := svc.SubmitAudit(t.Context(), testAppID, mpdev.AuditInput{}); err != nil {
				t.Fatal(err)
			}
			row := store.rows[0]
			if row.AuditID != 2 || row.Stage != mpversion.StageAuditing || row.AuditEvidenceID != 2 || row.AuditSubmittedAt < started {
				t.Fatalf("新提审未替换旧证据: %+v", row)
			}
			// 模拟滚动升级中的老处理器：只写审核结果和旧回调原值，不会更新来源标记。
			legacy := *row
			legacy.Stage, legacy.AuditScreenshot = mpversion.StageAuditFail, "old-callback"
			if legacy.ScreenshotOwnedBy(before) || legacy.ScreenshotOwnedBy(tc.after) {
				t.Fatal("旧实例结束在审单后，不应把未核验的原始截图开放给新绑定")
			}
			if _, err := svc.SyncFromWeixin(t.Context(), testAppID); err != nil {
				t.Fatal(err)
			}
			row = store.rows[0]
			if row.ScreenshotOwnedBy(before) != tc.want || row.ScreenshotOwnedBy(tc.after) != tc.want {
				t.Fatalf("归属核验: %+v", row)
			}
		})
	}
}

func TestScreenshotDelayedCallbackAfterRebinding(t *testing.T) {
	binding := mpversion.ScreenshotBinding{TenantID: 7, BoundAt: time.Unix(100, 0)}
	for _, tc := range []struct {
		name                 string
		failTime, createTime int64
		fromQuery, wantRaw   string
		wantVisible          bool
	}{
		{"迁入前的驳回事件", 90, 110, "", "callback-media", false},
		{"本单提审前的驳回事件", 102, 0, "", "callback-media", false},
		{"同秒不可判断", 105, 0, "", "callback-media", false},
		{"缺时间不能使用本地收件时间", 0, 0, "", "callback-media", false},
		{"本单提交后的驳回事件", 106, 0, "", "callback-media", true},
		{"事件创建时间明确", 0, 107, "", "callback-media", true},
		{"微信当前单直接返回素材", 90, 0, "current-media", "current-media", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &fakeVersions{}
			if err := store.Insert(t.Context(), &mpversion.Version{
				AuthorizerAppID: testAppID, Stage: mpversion.StageAuditing, AuditID: 9,
				AuditEvidence: mpversion.AuditEvidence{AuditEvidenceID: 9, AuditTenantID: 7, AuditBoundAt: &binding.BoundAt, AuditSubmittedAt: 105, AuditScreenshotUnverified: true},
			}); err != nil {
				t.Fatal(err)
			}
			wx := &fakeWx{latestAudit: &wxopen.AuditStatus{AuditID: 9, Status: wxopen.AuditStatusRejected, ScreenShot: tc.fromQuery}}
			h := mpdev.NewAuditFailHandler(newService(t, wx, store), discardLogger())
			if err := h.Handle(t.Context(), &callback.Message{
				Event: callback.EventWeappAuditFail, AuthorizerAppid: testAppID, FailTime: tc.failTime, CreateTime: tc.createTime,
				Reason: "驳回", ScreenShot: "callback-media",
			}); err != nil {
				t.Fatal(err)
			}
			row := store.rows[0]
			if row.Stage != mpversion.StageAuditFail || row.AuditScreenshot != tc.wantRaw || row.AuditReason != "驳回" || row.AuditSubmittedAt != 105 {
				t.Fatalf("原审核结果或证据被改变: %+v", row)
			}
			if got := row.ScreenshotOwnedBy(binding); got != tc.wantVisible {
				t.Fatalf("截图可见=%v, want %v", got, tc.wantVisible)
			}
		})
	}
}

func TestScreenshotRecoverQueryEvidence(t *testing.T) {
	binding := mpversion.ScreenshotBinding{TenantID: 7, BoundAt: time.Unix(100, 0)}
	local := mpversion.AuditEvidence{AuditEvidenceID: 9, AuditTenantID: 7, AuditBoundAt: &binding.BoundAt, AuditSubmittedAt: 105, AuditScreenshotUnverified: true}
	legacy := mpversion.AuditEvidence{AuditScreenshotUnverified: true}
	old := local
	old.AuditTenantID = 6
	for _, tc := range []struct {
		name       string
		evidence   mpversion.AuditEvidence
		raw, query string
		submitted  int64
		want       bool
	}{
		{"旧单保留同素材", legacy, "A", "A", 105, true},
		{"旧单同时补图", legacy, "", "A", 105, true},
		{"首次同步只有素材", mpversion.AuditEvidence{}, "A", "A", 105, true},
		{"已确认素材后补时间", mpversion.AuditEvidence{}, "A", "", 105, true},
		{"仅补缺失绑定", mpversion.AuditEvidence{AuditEvidenceID: 9, AuditSubmittedAt: 105}, "A", "A", 105, true},
		{"已有本地证据无需微信时间", local, "A", "A", 0, true},
		{"查单时间与绑定冲突", local, "A", "A", 99, false},
		{"查单时间在未来", local, "A", "A", time.Now().Unix() + 3600, false},
		{"不认其他素材", legacy, "a", "A", 105, false},
		{"已绑定不换绑", old, "A", "A", 105, false},
		{"迁入前提审", legacy, "A", "A", 99, false},
		{"同秒提审", legacy, "A", "A", 100, false},
		{"未来时间", legacy, "A", "A", time.Now().Unix() + 3600, false},
		{"旧单缺时间", legacy, "A", "A", 0, false},
		{"不以单号替代素材核验", legacy, "A", "", 105, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &fakeVersions{}
			at := time.Unix(110, 0)
			v := &mpversion.Version{AuthorizerAppID: testAppID, Stage: mpversion.StageAuditFail, AuditID: 9, AuditedAt: &at,
				AuditScreenshot: tc.raw, AuditEvidence: tc.evidence, AuditReason: "原反馈", AutoRelease: true}
			if err := store.Insert(t.Context(), v); err != nil {
				t.Fatal(err)
			}
			wx := &fakeWx{latestAudit: &wxopen.AuditStatus{AuditID: 9, Status: wxopen.AuditStatusRejected, SubmitAuditTime: tc.submitted, ScreenShot: tc.query}}
			enqueued := 0
			svc := mpdev.NewService(mpdev.Deps{Versions: store, AuthToken: fakeAuthToken{value: "token"}, Wx: wx, Profiles: &fakeProfiles{accountType: 2}, Logger: discardLogger(),
				ScreenshotBinding: func(context.Context, string) (mpversion.ScreenshotBinding, error) { return binding, nil },
				Screenshots:       screenshotQueue{ensure: func(mpversion.ScreenshotKey) error { enqueued++; return nil }},
			})
			for range 2 {
				if out, err := svc.SyncFromWeixin(t.Context(), testAppID); err != nil || out.AuditApplied {
					t.Fatalf("重复应用审核: %+v %v", out, err)
				}
			}
			got := store.rows[0]
			if got.Stage != mpversion.StageAuditFail || got.AuditReason != "原反馈" || !got.AuditedAt.Equal(at) || wx.releaseCalls != 0 || len(store.rows) != 1 {
				t.Fatalf("改变审核或发布: %+v", got)
			}
			if got.ScreenshotOwnedBy(binding) != tc.want || tc.want && (got.AuditSubmittedAt != 105 || got.AuditScreenshot != "A" || enqueued != 1) || !tc.want && (got.AuditScreenshot != tc.raw || enqueued != 0) {
				t.Fatalf("截图归属或登记错误: %+v, 登记 %d 次", got, enqueued)
			}
		})
	}
}

func TestScreenshotExternalEvidence(t *testing.T) {
	binding := mpversion.ScreenshotBinding{TenantID: 7, BoundAt: time.Unix(100, 0)}
	for _, submitted := range []int64{0, 90, 100, 101, time.Now().Unix() + 3600} {
		store := &fakeVersions{}
		wx := &fakeWx{latestAudit: &wxopen.AuditStatus{AuditID: 9, Status: wxopen.AuditStatusRejected, SubmitAuditTime: submitted, ScreenShot: "A"}}
		svc := mpdev.NewService(mpdev.Deps{Versions: store, AuthToken: fakeAuthToken{value: "token"}, Wx: wx, Profiles: &fakeProfiles{accountType: 2}, Logger: discardLogger(),
			ScreenshotBinding: func(context.Context, string) (mpversion.ScreenshotBinding, error) { return binding, nil },
		})
		out, err := svc.SyncFromWeixin(t.Context(), testAppID)
		if err != nil || !out.AuditApplied || len(store.rows) != 1 {
			t.Fatalf("正常校准受影响: %+v, %v", out, err)
		}
		row := store.rows[0]
		if row.ScreenshotOwnedBy(binding) != (submitted == 101) {
			t.Fatalf("微信提审时间 %d, 归属证据 %+v", submitted, row)
		}
		if submitted == 101 && row.AuditSubmittedAt != submitted {
			t.Fatal("未使用微信提审时间")
		}
	}
}
