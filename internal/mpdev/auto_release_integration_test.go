//go:build integration

package mpdev_test

import (
	"context"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpversion"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func TestAutoReleaseMySQL(t *testing.T) {
	db := testdb.Open(t)
	const app = "wx_auto_release_test"
	t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM mp_version WHERE authorizer_appid=?", app) })
	store := mpversion.NewRepository(db, testdb.IDGen(t, db, "mp_version"))
	wx := &fakeWx{auditID: 27, latestAudit: &wxopen.AuditStatus{AuditID: 27, Status: wxopen.AuditStatusSuccess}, releaseErr: &wxopen.APIError{ErrCode: 85019, ErrMsg: "release rejected"}}
	svc := mpdev.NewService(mpdev.Deps{Wx: wx, AuthToken: fakeAuthToken{value: "token"}, Versions: store, Profiles: &fakeProfiles{accountType: 2}, Logger: discardLogger()})
	ctx := context.Background()
	old := &mpversion.Version{AuthorizerAppID: app, Stage: mpversion.StageAuditOK, AuditID: 26, AutoRelease: true, AutoReleaseStatus: mpversion.AutoRunning}
	if err := store.Insert(ctx, old); err != nil {
		t.Fatal(err)
	}
	trial, err := svc.Commit(ctx, app, mpdev.CommitInput{UserVersion: "same"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SubmitAudit(ctx, app, mpdev.AuditInput{}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetAutoRelease(ctx, app, trial.ID, 27, true); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Commit(ctx, app, mpdev.CommitInput{UserVersion: "same"}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := svc.SyncFromWeixin(ctx, app); err != nil {
			t.Fatal(err)
		}
	}
	if err := mpdev.NewAuditSuccessHandler(svc, discardLogger()).Handle(ctx, &callback.Message{AuthorizerAppid: app, SuccTime: 123456}); err != nil {
		t.Fatal(err)
	}
	v, err := store.GetByID(ctx, old.ID)
	if err != nil || v.Stage != mpversion.StageAuditExpired || v.AutoReleaseStatus != mpversion.AutoFailed || v.AutoReleaseError == "" {
		t.Fatal(err, v)
	}
	slots, err := svc.Slots(ctx, app)
	if err != nil || slots.Approved == nil || slots.Approved.ID != trial.ID || slots.Approved.AutoReleaseStatus != "failed" || slots.Approved.AutoReleaseError == "" || slots.Trial.ID == trial.ID || wx.releaseCalls != 1 {
		t.Fatal(err, slots)
	}
	if won, err := store.FinishAudit(ctx, slots.Approved); err != nil || won {
		t.Fatal("duplicate transition", won, err)
	}
	wx.releaseErr = nil
	if _, err := svc.Release(ctx, app, trial.ID, 27); err != nil {
		t.Fatal(err)
	}
	slots, err = svc.Slots(ctx, app)
	if err != nil || slots.Approved != nil || slots.Released == nil || slots.Released.ID != trial.ID || slots.Released.AutoReleaseStatus != "failed" || wx.releaseCalls != 2 {
		t.Fatal(err, slots)
	}
}
