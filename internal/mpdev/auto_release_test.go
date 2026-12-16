package mpdev_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpversion"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func autoFixture(t *testing.T) (*mpdev.Service, *fakeWx, *fakeVersions) {
	t.Helper()
	vs := &fakeVersions{}
	wx := &fakeWx{auditID: 11, latestAudit: &wxopen.AuditStatus{AuditID: 11, Status: wxopen.AuditStatusSuccess}}
	svc := newService(t, wx, vs)
	v, err := svc.Commit(t.Context(), testAppID, mpdev.CommitInput{UserVersion: "A"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.SubmitAudit(t.Context(), testAppID, mpdev.AuditInput{VersionID: v.ID, AutoRelease: true}); err != nil {
		t.Fatal(err)
	}
	return svc, wx, vs
}

func TestAutoReleaseOnce(t *testing.T) {
	svc, wx, vs := autoFixture(t)
	ctx := t.Context()
	if _, err := svc.Commit(ctx, testAppID, mpdev.CommitInput{UserVersion: "B"}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := svc.SyncFromWeixin(ctx, testAppID); err != nil {
			t.Fatal(err)
		}
	}
	if err := mpdev.NewAuditSuccessHandler(svc, discardLogger()).Handle(ctx, &callback.Message{AuthorizerAppid: testAppID, SuccTime: 1700000013}); err != nil {
		t.Fatal(err)
	}
	if wx.releaseCalls != 1 || len(vs.rows) != 2 || vs.rows[0].Stage != mpversion.StageReleased || vs.rows[0].AutoReleaseStatus != "success" || vs.rows[1].Stage != mpversion.StageCommitted {
		t.Fatalf("calls %d rows %+v A %+v", wx.releaseCalls, vs.rows, vs.rows[0])
	}
}

func TestAutoReleaseToggleAndWithdraw(t *testing.T) {
	svc, wx, vs := autoFixture(t)
	ctx := t.Context()
	for _, enabled := range []bool{false, true, true} {
		v, err := svc.SetAutoRelease(ctx, testAppID, 1, 11, enabled)
		if err != nil || v.AutoRelease != enabled {
			t.Fatal(err, v)
		}
	}
	if _, err := svc.WithdrawAudit(ctx, testAppID); err != nil {
		t.Fatal(err)
	}
	wx.auditID = 12
	if _, err := svc.SubmitAudit(ctx, testAppID, mpdev.AuditInput{}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []struct {
		app       string
		id, audit int64
	}{{testAppID, 1, 11}, {"other", 1, 12}, {testAppID, 2, 12}} {
		if _, err := svc.SetAutoRelease(ctx, key.app, key.id, key.audit, true); err == nil {
			t.Fatal(key)
		}
	}
	if _, err := svc.SyncFromWeixin(ctx, testAppID); err != nil {
		t.Fatal(err)
	}
	if vs.rows[0].Stage != mpversion.StageAuditing || vs.rows[0].AutoRelease {
		t.Fatal(vs.rows[0])
	}
	wx.latestAudit.AuditID = 12
	if _, err := svc.SyncFromWeixin(ctx, testAppID); err != nil {
		t.Fatal(err)
	}
	if wx.releaseCalls != 0 || vs.rows[0].Stage != mpversion.StageAuditOK {
		t.Fatal(vs.rows[0])
	}
	if _, err := svc.SetAutoRelease(ctx, testAppID, 1, 12, true); err == nil {
		t.Fatal("changed after approval")
	}
}

func TestAutoReleaseFailureAndManual(t *testing.T) {
	svc, wx, vs := autoFixture(t)
	ctx := t.Context()
	wx.releaseErr = &wxopen.APIError{ErrCode: 85019, ErrMsg: "拒绝发布"}
	for range 2 {
		if _, err := svc.SyncFromWeixin(ctx, testAppID); err != nil {
			t.Fatal(err)
		}
	}
	if wx.releaseCalls != 1 || vs.rows[0].AutoReleaseStatus != "failed" || !strings.Contains(vs.rows[0].AutoReleaseError, "85019") || vs.rows[0].Stage != mpversion.StageAuditOK {
		t.Fatal(vs.rows[0])
	}
	wx.releaseErr = nil
	if _, err := svc.Release(ctx, testAppID, 1, 10); err == nil {
		t.Fatal("stale manual release")
	}
	v, err := svc.Release(ctx, testAppID, 1, 11)
	if err != nil || v.Stage != mpversion.StageReleased || v.AutoReleaseStatus != "failed" || wx.releaseCalls != 2 {
		t.Fatal(err, v)
	}
}

func TestAutoReleaseCallbackSkipsAuditQueryAndExcludesConcurrentRelease(t *testing.T) {
	svc, wx, vs := autoFixture(t)
	h := mpdev.NewAuditSuccessHandler(svc, discardLogger())
	msg := &callback.Message{AuthorizerAppid: testAppID, SuccTime: time.Now().Unix()}
	wx.latestAudit.Status = wxopen.AuditStatusPending
	entered, finish := make(chan struct{}), make(chan struct{})
	wx.releaseHook = func(ctx context.Context) {
		close(entered)
		select {
		case <-finish:
		case <-ctx.Done():
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := h.Handle(ctx, msg); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case <-entered:
		if wx.latestCalls != 0 || vs.rows[0].AutoReleaseStatus != mpversion.AutoRunning {
			t.Errorf("审核查询次数 %d，版本 %+v", wx.latestCalls, vs.rows[0])
		}
	case <-time.After(time.Second):
		t.Fatal("release did not start")
	}
	if _, err := svc.Release(t.Context(), testAppID, 1, 11); err == nil {
		t.Error("double release")
	}
	if _, err := svc.SyncFromWeixin(t.Context(), testAppID); err == nil {
		t.Error("concurrent sync")
	}
	close(finish)
	deadline := time.Now().Add(time.Second)
	for {
		_, err := svc.SyncFromWeixin(t.Context(), testAppID)
		if err == nil {
			break
		}
		if !errors.Is(err, mpdev.ErrVersionBusy) || time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	if err := h.Handle(t.Context(), msg); err != nil {
		t.Fatal(err)
	}
	if wx.releaseCalls != 1 || vs.rows[0].Stage != mpversion.StageReleased || vs.rows[0].AutoReleaseStatus != mpversion.AutoSuccess {
		t.Fatal(wx.releaseCalls, vs.rows[0])
	}
}

func TestAutoReleaseCallbackTokenFailureKeepsApproval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, wx, vs := autoFixture(t)
		svc := mpdev.NewService(mpdev.Deps{
			Wx: wx, Versions: vs, Profiles: &fakeProfiles{accountType: 2},
			AuthToken: fakeAuthToken{err: context.DeadlineExceeded}, Logger: discardLogger(),
		})
		h := mpdev.NewAuditSuccessHandler(svc, discardLogger())
		msg := &callback.Message{AuthorizerAppid: testAppID, SuccTime: time.Now().Unix()}
		if err := h.Handle(t.Context(), msg); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		v := vs.rows[0]
		if v.Stage != mpversion.StageAuditOK || v.AutoReleaseStatus != mpversion.AutoFailed ||
			!strings.Contains(v.AutoReleaseError, "令牌") || wx.releaseCalls != 0 {
			t.Fatal(v, wx.releaseCalls)
		}
	})
}

func TestAutoReleaseExpiredRunning(t *testing.T) {
	svc, wx, vs := autoFixture(t)
	v := vs.rows[0]
	v.Stage = mpversion.StageAuditOK
	v.AutoReleaseStatus = "running"
	v.UpdatedAt = time.Now().Add(-time.Minute * 2)
	if _, err := svc.SyncFromWeixin(t.Context(), testAppID); err != nil {
		t.Fatal(err)
	}
	if wx.releaseCalls != 0 || vs.rows[0].AutoReleaseStatus != "failed" || !strings.Contains(vs.rows[0].AutoReleaseError, "核对") {
		t.Fatal(vs.rows[0])
	}
}

func TestLateSuccessAfterSyncDoesNotApproveNextAudit(t *testing.T) {
	svc, wx, vs := autoFixture(t)
	ctx := t.Context()
	if _, err := svc.SetAutoRelease(ctx, testAppID, 1, 11, false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Commit(ctx, testAppID, mpdev.CommitInput{UserVersion: "B"}); err != nil {
		t.Fatal(err)
	}
	// B 在 A 审核期间已上传，A 的通过通知晚于手动同步和 B 提审到达。
	committed := time.Unix(1700000000, 0)
	vs.rows[1].CommittedAt = &committed
	if _, err := svc.SyncFromWeixin(ctx, testAppID); err != nil {
		t.Fatal(err)
	}
	wx.auditID = 12
	if _, err := svc.SubmitAudit(ctx, testAppID, mpdev.AuditInput{}); err != nil {
		t.Fatal(err)
	}
	wx.latestAudit = &wxopen.AuditStatus{AuditID: 12, Status: wxopen.AuditStatusPending}
	if err := mpdev.NewAuditSuccessHandler(svc, discardLogger()).Handle(ctx, &callback.Message{AuthorizerAppid: testAppID, SuccTime: 1700000013}); err != nil {
		t.Fatal(err)
	}
	if vs.rows[1].Stage != mpversion.StageAuditing || vs.rows[0].Stage != mpversion.StageAuditOK {
		t.Fatalf("A=%+v B=%+v", vs.rows[0], vs.rows[1])
	}
}

func TestManualReleaseChecksLatestApproval(t *testing.T) {
	svc, wx, _ := autoFixture(t)
	ctx := t.Context()
	if _, err := svc.SetAutoRelease(ctx, testAppID, 1, 11, false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SyncFromWeixin(ctx, testAppID); err != nil {
		t.Fatal(err)
	}
	wx.latestAudit.AuditID = 12
	if _, err := svc.Release(ctx, testAppID, 1, 11); err == nil || wx.releaseCalls != 0 {
		t.Fatal(err, wx.releaseCalls)
	}
	wx.latestAudit.Status = wxopen.AuditStatusPending
	if _, err := svc.Release(ctx, testAppID, 1, 11); !errors.Is(err, mpdev.ErrApprovalChanged) || wx.releaseCalls != 0 {
		t.Fatal(err, wx.releaseCalls)
	}
}

func TestAutoReleaseTimeoutAndSaveFailure(t *testing.T) {
	t.Run("timeout", func(t *testing.T) {
		svc, wx, vs := autoFixture(t)
		wx.releaseErr = context.DeadlineExceeded
		for range 2 {
			if _, err := svc.SyncFromWeixin(t.Context(), testAppID); err != nil {
				t.Fatal(err)
			}
		}
		if wx.releaseCalls != 1 || vs.rows[0].AutoReleaseStatus != "failed" || !strings.Contains(vs.rows[0].AutoReleaseError, "核对") {
			t.Fatal(wx.releaseCalls, vs.rows[0])
		}
	})
	t.Run("save", func(t *testing.T) {
		svc, wx, vs := autoFixture(t)
		ctx := t.Context()
		if err := vs.Insert(ctx, &mpversion.Version{AuthorizerAppID: testAppID, Stage: mpversion.StageReleased}); err != nil {
			t.Fatal(err)
		}
		wx.releaseHook = func(context.Context) { vs.updateErr = errors.New("db write failed") }
		if _, err := svc.SyncFromWeixin(ctx, testAppID); !errors.Is(err, mpdev.ErrReleaseSave) {
			t.Fatal(err)
		}
		if vs.rows[1].Stage != mpversion.StageReleased || vs.rows[0].AutoReleaseStatus != "running" {
			t.Fatal(vs.rows)
		}
	})
}

func TestAuditCallbackPredatingCurrentSubmissionIsIgnored(t *testing.T) {
	svc, wx, vs := autoFixture(t)
	wx.latestAudit = &wxopen.AuditStatus{AuditID: 11, Status: wxopen.AuditStatusRejected, Reason: "本次反馈", SubmitAuditTime: 200}
	h := mpdev.NewAuditFailHandler(svc, discardLogger())
	for _, event := range []struct {
		at     int64
		reason string
	}{{100, "上次反馈"}, {300, "本次反馈"}} {
		if err := h.Handle(t.Context(), &callback.Message{AuthorizerAppid: testAppID, FailTime: event.at, Reason: event.reason}); err != nil {
			t.Fatal(err)
		}
		if event.at == 100 && vs.rows[0].Stage != mpversion.StageAuditing {
			t.Fatal(vs.rows[0])
		}
	}
	if vs.rows[0].AuditReason != "本次反馈" || wx.releaseCalls != 0 {
		t.Fatal(vs.rows[0])
	}
}
