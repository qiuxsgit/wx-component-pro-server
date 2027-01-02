package mpdev_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpversion"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

const testAppID = "wxmini0001"

func TestCommitNotSent(t *testing.T) {
	locks := cache.NewLocal()
	if ok, err := locks.SetNX(t.Context(), "wxcp:mp:version:"+testAppID, "other", time.Minute); err != nil || !ok {
		t.Fatalf("lock: %v, %v", ok, err)
	}
	wx := &fakeWx{commitErr: context.DeadlineExceeded}
	deps := mpdev.Deps{Wx: wx, Cache: locks, Profiles: &fakeProfiles{accountType: 2}, AuthToken: fakeAuthToken{err: context.DeadlineExceeded}}
	_, err := mpdev.NewService(deps).Commit(t.Context(), testAppID, mpdev.CommitInput{})
	mustErrIs(t, err, mpdev.ErrVersionBusy)
	mustErrIs(t, err, mpdev.ErrCommitNotSent)

	deps.Cache = nil
	_, err = mpdev.NewService(deps).Commit(t.Context(), testAppID, mpdev.CommitInput{})
	mustErrIs(t, err, context.DeadlineExceeded)
	mustErrIs(t, err, mpdev.ErrCommitNotSent)
	if wx.commitCalls != 0 {
		t.Fatalf("未取得令牌时提交了 %d 次", wx.commitCalls)
	}

	deps.AuthToken = fakeAuthToken{value: "token"}
	_, err = mpdev.NewService(deps).Commit(t.Context(), testAppID, mpdev.CommitInput{})
	mustErrIs(t, err, context.DeadlineExceeded)
	if errors.Is(err, mpdev.ErrCommitNotSent) || wx.commitCalls != 1 {
		t.Fatalf("提交超时: calls=%d, err=%v", wx.commitCalls, err)
	}
}

func TestCommitInsertsRowAfterWeixinSucceeds(t *testing.T) {
	wx, vs := &fakeWx{}, &fakeVersions{}
	svc := newService(t, wx, vs)

	v, err := svc.Commit(context.Background(), testAppID, mpdev.CommitInput{
		TemplateID: 7, UserVersion: "1.2.0", UserDesc: "改首页", ExtJSON: `{"a":1}`,
	})
	if err != nil {
		t.Fatalf("Commit() error = %v", err)
	}
	if v.Stage != mpversion.StageCommitted || v.CommittedAt == nil {
		t.Errorf("v = %+v", v)
	}
	if len(vs.rows) != 1 || vs.rows[0].TemplateID != 7 {
		t.Errorf("rows = %+v", vs.rows)
	}
}

// 微信失败时绝不能留下一条本地"体验版"——界面把本地那行当真相源展示。
func TestCommitDoesNotRecordWhenWeixinFails(t *testing.T) {
	wx := &fakeWx{commitErr: &wxopen.APIError{ErrCode: 85013, ErrMsg: "invalid ext_json"}}
	vs := &fakeVersions{}
	svc := newService(t, wx, vs)

	if _, err := svc.Commit(context.Background(), testAppID, mpdev.CommitInput{}); err == nil {
		t.Fatal("Commit() error = nil, want non-nil")
	}
	if len(vs.rows) != 0 {
		t.Fatalf("微信失败却落了 %d 行", len(vs.rows))
	}
}

// 公众号够不到代小程序接口，必须显式报错而不是静默返回空。
func TestOfficialAccountRejected(t *testing.T) {
	svc := mpdev.NewService(mpdev.Deps{
		Wx:             &fakeWx{},
		ComponentToken: fakeToken{value: "c"},
		AuthToken:      fakeAuthToken{value: "a"},
		Versions:       &fakeVersions{},
		Profiles:       &fakeProfiles{accountType: 1},
		Logger:         discardLogger(),
	})

	_, err := svc.Commit(context.Background(), "wxmp0001", mpdev.CommitInput{})
	mustErrIs(t, err, mpdev.ErrNotMiniProgram)
	mustErrIs(t, err, mpdev.ErrCommitNotSent)
}

// 账号信息还没拉过（授权落库时账号信息那一步可能失败过）不等于"不是小程序"，不能据此拦下。
func TestMissingProfileDoesNotBlock(t *testing.T) {
	wx := &fakeWx{}
	svc := mpdev.NewService(mpdev.Deps{
		Wx:             wx,
		ComponentToken: fakeToken{value: "c"},
		AuthToken:      fakeAuthToken{value: "a"},
		Versions:       &fakeVersions{},
		Profiles:       &fakeProfiles{notFound: true},
		Logger:         discardLogger(),
	})

	if _, err := svc.Commit(context.Background(), testAppID, mpdev.CommitInput{}); err != nil {
		t.Fatalf("Commit() error = %v，账号信息缺失时应放行由微信裁决", err)
	}
	if wx.commitCalls != 1 {
		t.Errorf("commitCalls = %d", wx.commitCalls)
	}
}

func TestSubmitAuditRequiresTrialVersion(t *testing.T) {
	svc := newService(t, &fakeWx{}, &fakeVersions{})

	_, err := svc.SubmitAudit(context.Background(), testAppID, mpdev.AuditInput{})
	mustErrIs(t, err, mpdev.ErrNoTrialVersion)
}

func TestSubmitAuditRejectsConcurrentAudit(t *testing.T) {
	vs := &fakeVersions{}
	_ = vs.Insert(context.Background(), &mpversion.Version{
		AuthorizerAppID: testAppID, Stage: mpversion.StageAuditing, AuditID: 1,
	})
	svc := newService(t, &fakeWx{auditID: 2}, vs)

	_, err := svc.SubmitAudit(context.Background(), testAppID, mpdev.AuditInput{})
	mustErrIs(t, err, mpdev.ErrAuditInProgress)
}

func TestSubmitAuditTrialDescription(t *testing.T) {
	wx := &fakeWx{auditID: 11}
	svc := newService(t, wx, &fakeVersions{})
	v, err := svc.Commit(t.Context(), testAppID, mpdev.CommitInput{UserVersion: "1.0", UserDesc: "trial description"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.SubmitAudit(t.Context(), testAppID, mpdev.AuditInput{VersionID: v.ID, AutoRelease: true, UseTrialDescription: true})
	if err != nil || wx.auditDesc != "trial description" {
		t.Fatal(err, wx.auditDesc)
	}
}

func TestSubmitAuditMovesTrialRowToAuditing(t *testing.T) {
	vs := &fakeVersions{}
	wx := &fakeWx{auditID: 55555}
	svc := newService(t, wx, vs)
	if _, err := svc.Commit(context.Background(), testAppID, mpdev.CommitInput{UserVersion: "1.0"}); err != nil {
		t.Fatalf("Commit() error = %v", err)
	}

	v, err := svc.SubmitAudit(context.Background(), testAppID, mpdev.AuditInput{VersionDesc: "首次"})
	if err != nil {
		t.Fatalf("SubmitAudit() error = %v", err)
	}
	if v.Stage != mpversion.StageAuditing || v.AuditID != 55555 {
		t.Errorf("v = %+v", v)
	}
	// 同一行推进，不是新插一行 —— 一次 commit 对应一条流水。
	if len(vs.rows) != 1 {
		t.Errorf("rows = %d, want 1", len(vs.rows))
	}
}

// 撤回后退回 committed（体验版还在），audit_id 保留作为"撤回过"的证据。
func TestWithdrawAuditReturnsRowToCommitted(t *testing.T) {
	vs := &fakeVersions{}
	_ = vs.Insert(context.Background(), &mpversion.Version{
		AuthorizerAppID: testAppID, Stage: mpversion.StageAuditing, AuditID: 42, UserVersion: "1.0",
	})
	wx := &fakeWx{}
	svc := newService(t, wx, vs)

	v, err := svc.WithdrawAudit(context.Background(), testAppID)
	if err != nil {
		t.Fatalf("WithdrawAudit() error = %v", err)
	}
	if wx.undoCalls != 1 {
		t.Errorf("undoCalls = %d", wx.undoCalls)
	}
	if v.Stage != mpversion.StageCommitted {
		t.Errorf("stage = %s, want committed", v.Stage)
	}
	if v.AuditID != 42 {
		t.Errorf("audit_id 被清掉了，撤回记录就查不到了")
	}
}

func TestWithdrawAuditWithoutAuditing(t *testing.T) {
	svc := newService(t, &fakeWx{}, &fakeVersions{})

	_, err := svc.WithdrawAudit(context.Background(), testAppID)
	mustErrIs(t, err, mpdev.ErrNoAuditing)
}

func TestReleaseRequiresApprovedVersion(t *testing.T) {
	vs := &fakeVersions{}
	_ = vs.Insert(context.Background(), &mpversion.Version{
		AuthorizerAppID: testAppID, Stage: mpversion.StageCommitted,
	})
	svc := newService(t, &fakeWx{}, vs)

	_, err := svc.Release(context.Background(), testAppID, 1, 0)
	mustErrIs(t, err, mpdev.ErrNoApprovedVersion)
}

// 发布要把旧线上版让位，否则会出现两行 released，"线上版"槽位短暂指错。
func TestReleaseSupersedesPreviousOnline(t *testing.T) {
	ctx := context.Background()
	vs := &fakeVersions{}
	_ = vs.Insert(ctx, &mpversion.Version{
		AuthorizerAppID: testAppID, Stage: mpversion.StageReleased, UserVersion: "1.0",
	})
	_ = vs.Insert(ctx, &mpversion.Version{
		AuthorizerAppID: testAppID, Stage: mpversion.StageAuditOK, UserVersion: "1.1", AuditID: 8,
	})
	svc := newService(t, &fakeWx{latestAudit: &wxopen.AuditStatus{AuditID: 8}}, vs)
	v, err := svc.Release(ctx, testAppID, 2, 8)
	if err != nil {
		t.Fatalf("Release() error = %v", err)
	}
	if v.UserVersion != "1.1" || v.Stage != mpversion.StageReleased || v.ReleasedAt == nil {
		t.Errorf("new online = %+v", v)
	}
	if vs.rows[0].Stage != mpversion.StageSuperseded {
		t.Errorf("旧线上版 stage = %s, want superseded", vs.rows[0].Stage)
	}
	if vs.rows[0].Note == "" {
		t.Error("旧线上版没有备注说明被谁顶替")
	}
}

func TestSlotsMapsThreeParallelSlots(t *testing.T) {
	ctx := context.Background()
	vs := &fakeVersions{}
	_ = vs.Insert(ctx, &mpversion.Version{
		AuthorizerAppID: testAppID, Stage: mpversion.StageReleased, UserVersion: "1.0",
	})
	_ = vs.Insert(ctx, &mpversion.Version{
		AuthorizerAppID: testAppID, Stage: mpversion.StageAuditing, UserVersion: "1.1", AuditID: 3,
	})
	_ = vs.Insert(ctx, &mpversion.Version{
		AuthorizerAppID: testAppID, Stage: mpversion.StageCommitted, UserVersion: "1.2",
	})
	svc := newService(t, &fakeWx{}, vs)

	slots, err := svc.Slots(ctx, testAppID)
	if err != nil {
		t.Fatalf("Slots() error = %v", err)
	}
	// 体验版是最后一次 commit —— 与审核中、线上版互相独立。
	if slots.Trial == nil || slots.Trial.UserVersion != "1.2" {
		t.Errorf("trial = %+v", slots.Trial)
	}
	if slots.Auditing == nil || slots.Auditing.UserVersion != "1.1" {
		t.Errorf("auditing = %+v", slots.Auditing)
	}
	if slots.Released == nil || slots.Released.UserVersion != "1.0" {
		t.Errorf("released = %+v", slots.Released)
	}
	if slots.Approved != nil {
		t.Errorf("approved = %+v, want nil", slots.Approved)
	}
}

func TestSlotsAllEmpty(t *testing.T) {
	svc := newService(t, &fakeWx{}, &fakeVersions{})

	slots, err := svc.Slots(context.Background(), testAppID)
	if err != nil {
		t.Fatalf("Slots() error = %v", err)
	}
	if slots.Trial != nil || slots.Auditing != nil || slots.Released != nil {
		t.Errorf("slots = %+v，空库时三格都应为 nil 而不是报错", slots)
	}
}

func TestRevertMarksTargetOnlineAndSupersedesCurrent(t *testing.T) {
	ctx := context.Background()
	vs := &fakeVersions{}
	_ = vs.Insert(ctx, &mpversion.Version{
		AuthorizerAppID: testAppID, Stage: mpversion.StageSuperseded, UserVersion: "1.0",
	})
	_ = vs.Insert(ctx, &mpversion.Version{
		AuthorizerAppID: testAppID, Stage: mpversion.StageReleased, UserVersion: "1.1",
	})
	wx := &fakeWx{}
	svc := newService(t, wx, vs)

	if err := svc.Revert(ctx, testAppID, "1.0"); err != nil {
		t.Fatalf("Revert() error = %v", err)
	}
	if wx.revertArg != "1.0" {
		t.Errorf("revertArg = %q", wx.revertArg)
	}
	if vs.rows[1].Stage != mpversion.StageSuperseded {
		t.Errorf("原线上版 stage = %s", vs.rows[1].Stage)
	}
	if vs.rows[0].Stage != mpversion.StageReleased || vs.rows[0].ReleasedAt == nil {
		t.Errorf("回退目标 = %+v", vs.rows[0])
	}
}

// 回退到本系统上线之前发布的版本时，本地没有那行 commit 记录 ——
// 补一条占位行，否则"线上版"这一格会空着，比标错还难查。
func TestRevertToUnknownVersionInsertsPlaceholder(t *testing.T) {
	ctx := context.Background()
	vs := &fakeVersions{}
	svc := newService(t, &fakeWx{}, vs)

	if err := svc.Revert(ctx, testAppID, "0.9"); err != nil {
		t.Fatalf("Revert() error = %v", err)
	}
	if len(vs.rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(vs.rows))
	}
	if vs.rows[0].Stage != mpversion.StageReleased || vs.rows[0].UserVersion != "0.9" {
		t.Errorf("placeholder = %+v", vs.rows[0])
	}
}

// [重要] 微信这套码里 0 是"审核成功"不是"未开始"。映射反了会把通过的版本标成驳回。
func TestSyncAppliesAuditStatusCodes(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		wantStage string
		wantApply bool
	}{
		{"0 是成功", wxopen.AuditStatusSuccess, mpversion.StageAuditOK, true},
		{"1 是驳回", wxopen.AuditStatusRejected, mpversion.StageAuditFail, true},
		{"2 审核中不是终态", wxopen.AuditStatusPending, mpversion.StageAuditing, false},
		{"3 已撤回不是终态", wxopen.AuditStatusWithdraw, mpversion.StageAuditing, false},
		{"4 审核延后不是终态", wxopen.AuditStatusDelayed, mpversion.StageAuditing, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			vs := &fakeVersions{}
			_ = vs.Insert(ctx, &mpversion.Version{
				AuthorizerAppID: testAppID, Stage: mpversion.StageAuditing, AuditID: 77,
			})
			wx := &fakeWx{latestAudit: &wxopen.AuditStatus{
				AuditID: 77, Status: tc.status, Reason: "类目不符",
			}}
			svc := newService(t, wx, vs)

			res, err := svc.SyncFromWeixin(ctx, testAppID)
			if err != nil {
				t.Fatalf("SyncFromWeixin() error = %v", err)
			}
			if res.AuditApplied != tc.wantApply {
				t.Errorf("AuditApplied = %v, want %v", res.AuditApplied, tc.wantApply)
			}
			if vs.rows[0].Stage != tc.wantStage {
				t.Errorf("stage = %s, want %s", vs.rows[0].Stage, tc.wantStage)
			}
		})
	}
}

// 从没提审过时微信回 errcode，那不是故障，不该让整次校准失败。
func TestSyncToleratesNoAuditRecord(t *testing.T) {
	wx := &fakeWx{
		latestErr:  &wxopen.APIError{ErrCode: 85058, ErrMsg: "no audit record"},
		historyErr: &wxopen.APIError{ErrCode: 85058, ErrMsg: "no history"},
	}
	svc := newService(t, wx, &fakeVersions{})

	res, err := svc.SyncFromWeixin(context.Background(), testAppID)
	if err != nil {
		t.Fatalf("SyncFromWeixin() error = %v", err)
	}
	if res.AuditApplied || res.Audit != nil {
		t.Errorf("res = %+v", res)
	}
}

// 网络类失败必须冒泡，不能与"微信明确说没有"混为一谈。
func TestSyncPropagatesTransportError(t *testing.T) {
	wx := &fakeWx{latestErr: errors.New("dial tcp: connection refused")}
	svc := newService(t, wx, &fakeVersions{})

	if _, err := svc.SyncFromWeixin(context.Background(), testAppID); err == nil {
		t.Fatal("SyncFromWeixin() error = nil, want non-nil")
	}
}

func TestBusinessDomainSettings(t *testing.T) {
	ctx := t.Context()
	official := mpdev.NewService(mpdev.Deps{Profiles: &fakeProfiles{accountType: 1}})
	_, err := official.BusinessDomains(ctx, testAppID)
	mustErrIs(t, err, mpdev.ErrNotMiniProgram)
	mustErrIs(t, official.ChangeBusinessDomains(ctx, testAppID, "add", []string{"https://a.cn"}), mpdev.ErrNotMiniProgram)

	const domain = "https://sub.a.cn"
	settings := &wxopen.BusinessDomainSettings{Effective: []string{"https://other.cn"}}
	var upstream error
	writes := 0
	wx := &fakeWx{
		businessRead: func(token string) (*wxopen.BusinessDomainSettings, error) {
			if token != "auth-token" {
				t.Fatal("未使用授权方令牌")
			}
			return settings, upstream
		},
		businessWrite: func(token, action string, domains []string) error {
			writes++
			if token != "auth-token" || (action != "add" && action != "delete") || len(domains) != 1 || domains[0] != domain {
				t.Fatalf("意外写入 %q %v", action, domains)
			}
			return upstream
		},
	}
	svc := newService(t, wx, &fakeVersions{})
	got, err := svc.BusinessDomains(ctx, testAppID)
	if err != nil || got.Configured != nil || len(got.Effective) != 1 {
		t.Fatal(got, err)
	}
	if err := svc.ChangeBusinessDomains(ctx, testAppID, "add", []string{domain}); err != nil {
		t.Fatal(err)
	}
	settings = &wxopen.BusinessDomainSettings{Configured: []string{}}
	got, err = svc.BusinessDomains(ctx, testAppID)
	if err != nil || got.Configured == nil || got.Effective != nil {
		t.Fatal(got, err)
	}
	tooMany := make([]string, 301)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("https://site%d.example.com", i)
	}
	for _, tc := range []struct {
		action  string
		domains []string
	}{
		{"set", []string{domain}}, {"get", []string{domain}}, {"delete", nil},
		{"add", []string{"http://a.cn"}}, {"delete", []string{"https://a.cn:443"}},
		{"add", []string{domain, "https://a.cn/path"}}, {"add", tooMany},
	} {
		mustErrIs(t, svc.ChangeBusinessDomains(ctx, testAppID, tc.action, tc.domains), mpdev.ErrDomainInvalid)
	}
	upstream = &wxopen.APIError{ErrCode: 48001, ErrMsg: "permission denied auth-token"}
	err = svc.ChangeBusinessDomains(ctx, testAppID, "delete", []string{domain})
	var api *wxopen.APIError
	if !errors.As(err, &api) || api.ErrCode != 48001 || api.ErrMsg != "permission denied ***" {
		t.Fatal(err)
	}
	_, err = svc.BusinessDomains(ctx, testAppID)
	if !errors.As(err, &api) || api.ErrCode != 48001 || api.ErrMsg != "permission denied ***" {
		t.Fatal(err)
	}
	upstream = context.DeadlineExceeded
	mustErrIs(t, svc.ChangeBusinessDomains(ctx, testAppID, "add", []string{domain}), mpdev.ErrDomainUnknown)
	if writes != 3 {
		t.Fatal(writes)
	}
}

func TestDomainsReturnsConfiguredAndEffective(t *testing.T) {
	wx := &fakeWx{domains: &wxopen.Domains{RequestDomain: []string{"https://cfg.example.com"}}}
	svc := newService(t, wx, &fakeVersions{})

	got, err := svc.Domains(context.Background(), testAppID)
	if err != nil {
		t.Fatalf("Domains() error = %v", err)
	}
	if got.Configured.RequestDomain[0] != "https://cfg.example.com" {
		t.Errorf("configured = %+v", got.Configured)
	}
	if got.Effective == nil || got.Effective.RequestDomain[0] != "https://live.example.com" {
		t.Errorf("effective = %+v", got.Effective)
	}
}

// 没发布过代码时生效域名接口会回 errcode，整页不该因此失败。
func TestDomainsToleratesMissingEffective(t *testing.T) {
	wx := &fakeWx{effectiveErr: &wxopen.APIError{ErrCode: 85008, ErrMsg: "no released version"}}
	svc := newService(t, wx, &fakeVersions{})

	got, err := svc.Domains(context.Background(), testAppID)
	if err != nil {
		t.Fatalf("Domains() error = %v", err)
	}
	if got.Effective != nil {
		t.Errorf("effective = %+v, want nil", got.Effective)
	}
}

func TestSetDomainsRejectsUnknownAction(t *testing.T) {
	svc := newService(t, &fakeWx{}, &fakeVersions{})

	if _, err := svc.SetDomains(context.Background(), testAppID, "wipe", wxopen.Domains{}); err == nil {
		t.Fatal("SetDomains() error = nil, want non-nil")
	}
}

func TestSetDomainsRetainsTransportDomains(t *testing.T) {
	wx := &fakeWx{domains: &wxopen.Domains{
		UDPDomain: []string{"udp://udp.example.com"}, TCPDomain: []string{"tcp://tcp.example.com"},
	}}
	svc := newService(t, wx, &fakeVersions{})
	_, err := svc.SetDomains(context.Background(), testAppID, "set", wxopen.Domains{RequestDomain: []string{}})
	if err != nil || len(wx.domainWrite.UDPDomain) != 1 || len(wx.domainWrite.TCPDomain) != 1 || wx.domainWrite.RequestDomain == nil {
		t.Fatalf("domain write = %+v, %v", wx.domainWrite, err)
	}
}

// setprivacysetting 是全量覆盖：调用方没传 setting_list 时必须用现有的补上，
// 否则"只改个联系邮箱"会把整份隐私类型说明清空。
func TestSetPrivacyKeepsExistingSettingList(t *testing.T) {
	existing := []wxopen.PrivacySettingItem{{PrivacyKey: "UserInfo", PrivacyText: "用于展示昵称"}}
	sdk := `[{"sdk_name":"地图"}]`
	wx := &fakeWx{privacy: &wxopen.PrivacySetting{SettingList: existing, SDKPrivacy: []byte(sdk)}}
	svc := newService(t, wx, &fakeVersions{})

	_, err := svc.SetPrivacy(context.Background(), testAppID,
		wxopen.PrivacyOwnerSetting{ContactEmail: "ops@example.com"}, nil, func() bool { return true })
	if err != nil {
		t.Fatalf("SetPrivacy() error = %v", err)
	}
	if len(wx.setPrivacyIn) != 1 || wx.setPrivacyIn[0].PrivacyKey != "UserInfo" {
		t.Fatalf("setting_list = %+v，未传时应沿用现有配置", wx.setPrivacyIn)
	}
	if string(wx.setPrivacySDK) != sdk {
		t.Fatalf("SDK configuration was lost: %s", wx.setPrivacySDK)
	}
}

func TestListVersionsReturnsTotal(t *testing.T) {
	ctx := context.Background()
	vs := &fakeVersions{}
	for i := 0; i < 3; i++ {
		_ = vs.Insert(ctx, &mpversion.Version{
			AuthorizerAppID: testAppID, Stage: mpversion.StageCommitted,
			CommittedAt: ptrTime(time.Now()),
		})
	}
	_ = vs.Insert(ctx, &mpversion.Version{
		AuthorizerAppID: testAppID, Stage: mpversion.StageAuditFail, AuditID: 9,
	})
	svc := newService(t, &fakeWx{}, vs)

	items, total, err := svc.ListVersions(ctx, testAppID, false, 10, 0)
	if err != nil {
		t.Fatalf("ListVersions() error = %v", err)
	}
	if len(items) != 4 || total != 4 {
		t.Errorf("items=%d total=%d", len(items), total)
	}

	audited, auditedTotal, err := svc.ListVersions(ctx, testAppID, true, 10, 0)
	if err != nil {
		t.Fatalf("ListVersions(onlyAudited) error = %v", err)
	}
	if len(audited) != 1 || auditedTotal != 1 {
		t.Errorf("audited=%d total=%d", len(audited), auditedTotal)
	}
}

func ptrTime(t time.Time) *time.Time { return &t }

func TestCommitSaveFailureIsNotRetryable(t *testing.T) {
	svc := newService(t, &fakeWx{}, &fakeVersions{insertErr: errors.New("db offline")})
	_, err := svc.Commit(t.Context(), testAppID, mpdev.CommitInput{TemplateID: 99})
	mustErrIs(t, err, mpdev.ErrCommitSave)
}

func TestSetPrivacyExplicitItems(t *testing.T) {
	for _, tc := range []struct {
		detected []string
		items    []wxopen.PrivacySettingItem
		valid    bool
	}{
		{nil, []wxopen.PrivacySettingItem{}, true},
		{[]string{"Album"}, []wxopen.PrivacySettingItem{{PrivacyKey: "Album", PrivacyText: "保存图片"}}, true},
		{[]string{"Album"}, []wxopen.PrivacySettingItem{}, false},
		{nil, []wxopen.PrivacySettingItem{{PrivacyKey: "Album", PrivacyText: " "}}, false},
		{nil, []wxopen.PrivacySettingItem{{PrivacyKey: "Album", PrivacyText: "保存"}, {PrivacyKey: "Album", PrivacyText: "上传"}}, false},
	} {
		wx := &fakeWx{privacy: &wxopen.PrivacySetting{PrivacyList: tc.detected, SDKPrivacy: []byte("[]")}}
		svc := newService(t, wx, &fakeVersions{})
		_, err := svc.SetPrivacy(t.Context(), testAppID, wxopen.PrivacyOwnerSetting{}, tc.items, func() bool { return true })
		if (err == nil) != tc.valid || (wx.setPrivacyIn != nil) != tc.valid || tc.valid && string(wx.setPrivacySDK) != "[]" {
			t.Errorf("%+v err=%v items=%v sdk=%s", tc, err, wx.setPrivacyIn, wx.setPrivacySDK)
		}
	}
}

func TestSetPrivacyReadbackFailure(t *testing.T) {
	wx := &fakeWx{readbackErr: context.DeadlineExceeded}
	svc := newService(t, wx, &fakeVersions{})
	_, err := svc.SetPrivacy(t.Context(), testAppID, wxopen.PrivacyOwnerSetting{}, nil, func() bool { return true })
	mustErrIs(t, err, mpdev.ErrPrivacyReadback)
	mustErrIs(t, err, context.DeadlineExceeded)
}

func TestSetPrivacySendsValidatedValues(t *testing.T) {
	wx := &fakeWx{privacy: &wxopen.PrivacySetting{PrivacyList: []string{"Album"}}}
	svc := newService(t, wx, &fakeVersions{})
	items := []wxopen.PrivacySettingItem{{PrivacyKey: " Album ", PrivacyText: " 保存图片 "}}
	_, err := svc.SetPrivacy(t.Context(), testAppID, wxopen.PrivacyOwnerSetting{}, items, func() bool { return true })
	if err != nil || len(wx.setPrivacyIn) != 1 || wx.setPrivacyIn[0].PrivacyKey != "Album" || wx.setPrivacyIn[0].PrivacyText != "保存图片" {
		t.Fatalf("sent items = %+v, err = %v", wx.setPrivacyIn, err)
	}
}

func TestSetPrivacyRechecksOwnershipAfterRead(t *testing.T) {
	wx := &fakeWx{}
	svc := newService(t, wx, &fakeVersions{})
	allowed := func() bool { return wx.privacyReads == 0 }
	_, err := svc.SetPrivacy(t.Context(), testAppID, wxopen.PrivacyOwnerSetting{}, nil, allowed)
	if !errors.Is(err, mpdev.ErrPrivacyWriteDenied) || wx.privacyReads != 1 || wx.setPrivacyIn != nil {
		t.Fatalf("reads=%d write=%v err=%v", wx.privacyReads, wx.setPrivacyIn, err)
	}
}
