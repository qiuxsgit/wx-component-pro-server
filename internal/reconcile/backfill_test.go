package reconcile_test

import (
	"context"
	"errors"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/reconcile"
)

// fakeRefresher 记录被刷过的 appid，并可对指定 appid 报错。
type fakeRefresher struct {
	called []string
	errs   map[string]error
}

func (f *fakeRefresher) RefreshProfile(_ context.Context, appID string) error {
	f.called = append(f.called, appID)
	return f.errs[appID]
}

// fakeLocal 是本地两份列表。
type fakeLocal struct {
	credentials []string
	profiles    []string
	credErr     error
}

func (f fakeLocal) ListAppIDsWithRefreshToken(context.Context) ([]string, error) {
	return f.credentials, f.credErr
}
func (f fakeLocal) ListAppIDs(context.Context) ([]string, error) { return f.profiles, nil }

// fakeLister 一页返完，模拟微信侧全量列表。
type fakeLister struct{ appIDs []string }

func (f fakeLister) GetAuthorizerList(_ context.Context, _, _ string, offset, _ int) ([]string, int, error) {
	if offset > 0 {
		return nil, len(f.appIDs), nil
	}
	return f.appIDs, len(f.appIDs), nil
}

// 一个账号失败不能中断整趟：对账的价值就是把全貌摆出来，
// 一次微信调用失败不该让另外两个账号的结论也看不见。
func TestBackfillCollectsFailuresWithoutAborting(t *testing.T) {
	r := &fakeRefresher{errs: map[string]error{"wxb": errors.New("40013 invalid appid")}}

	got := reconcile.Backfill(context.Background(), r, []string{"wxa", "wxb", "wxc"})

	if len(r.called) != 3 {
		t.Fatalf("被调用 %d 次，want 3（失败不该中断后续）", len(r.called))
	}
	if len(got.Refreshed) != 2 || got.Refreshed[0] != "wxa" || got.Refreshed[1] != "wxc" {
		t.Errorf("Refreshed = %v, want [wxa wxc]", got.Refreshed)
	}
	if len(got.Failed) != 1 || got.Failed[0].AppID != "wxb" {
		t.Fatalf("Failed = %+v, want 一条 wxb", got.Failed)
	}
	// 原因要带出来：对账页的使用者未必登得上机器看日志。
	if got.Failed[0].Reason == "" {
		t.Error("Failed[0].Reason 为空，运维看不到失败原因")
	}
}

// 「本地有凭据、微信侧无」的账号不去拉：api_get_authorizer_info 对未授权账号必然失败，
// 拉了只会把一堆预期内的失败塞进结果里，掩盖真正该看的那几条。
func TestRunAndBackfillSkipsLocalOnly(t *testing.T) {
	local := fakeLocal{
		credentials: []string{"wxboth", "wxlocalonly"},
		profiles:    []string{"wxboth"},
	}
	r := &fakeRefresher{}

	report, err := reconcile.RunAndBackfill(context.Background(),
		fakeLister{appIDs: []string{"wxboth", "wxwxonly"}}, local, r, "ctok", "wxcomp")
	if err != nil {
		t.Fatalf("RunAndBackfill() error = %v", err)
	}

	if len(r.called) != 1 || r.called[0] != "wxboth" {
		t.Fatalf("实际刷了 %v，want 只刷 [wxboth]", r.called)
	}
	if report.Backfill == nil {
		t.Fatal("Backfill 为 nil —— 做了补齐就必须能与只读对账区分开")
	}
	if len(report.Backfill.Skipped) != 1 || report.Backfill.Skipped[0] != "wxlocalonly" {
		t.Errorf("Skipped = %v, want [wxlocalonly]", report.Backfill.Skipped)
	}
	// 对账本身的结论不受补齐影响。
	if len(report.WxOnly) != 1 || report.WxOnly[0] != "wxwxonly" {
		t.Errorf("WxOnly = %v, want [wxwxonly]", report.WxOnly)
	}
}

// 缺账号信息的那类必须真的被刷到——它正是这次补齐能力要解决的问题。
func TestRunAndBackfillRefreshesMissingProfile(t *testing.T) {
	local := fakeLocal{
		credentials: []string{"wxa", "wxb"},
		profiles:    nil, // 账号信息落库失败过时 authorizer 表可能一行都没有
	}
	r := &fakeRefresher{}

	report, err := reconcile.RunAndBackfill(context.Background(),
		fakeLister{appIDs: []string{"wxa", "wxb"}}, local, r, "ctok", "wxcomp")
	if err != nil {
		t.Fatalf("RunAndBackfill() error = %v", err)
	}

	if len(report.MissingProfile) != 2 {
		t.Fatalf("MissingProfile = %v, want 两个", report.MissingProfile)
	}
	if len(report.Backfill.Refreshed) != 2 {
		t.Fatalf("Refreshed = %v, want 两个都刷到", report.Backfill.Refreshed)
	}
}

// 只读对账不带补齐结果：nil 与「补了但一个都没成」必须区分得开。
func TestRunLeavesBackfillNil(t *testing.T) {
	report, err := reconcile.Run(context.Background(),
		fakeLister{appIDs: []string{"wxa"}},
		fakeLocal{credentials: []string{"wxa"}, profiles: []string{"wxa"}}, "ctok", "wxcomp")
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if report.Backfill != nil {
		t.Errorf("Backfill = %+v, want nil", report.Backfill)
	}
}

func TestReleaseCheckReconcile(t *testing.T) {
	local := fakeLocal{
		credentials: []string{"wxd101a85aa106f53e", "real"},
		profiles:    []string{"wxd101a85aa106f53e", "real"},
	}
	wx := fakeLister{appIDs: []string{"wx570bc396a51b8ff8", "real"}}
	r := &fakeRefresher{}
	report, err := reconcile.RunAndBackfill(t.Context(), wx, local, r, "ctok", "wxcomp")
	if err != nil {
		t.Fatal(err)
	}
	if report.WxTotal != 1 || report.LocalCredentialTotal != 1 || report.LocalProfileTotal != 1 ||
		report.Both != 1 || len(report.WxOnly)+len(report.LocalOnly)+len(report.Backfill.Skipped) != 0 ||
		len(r.called) != 1 || r.called[0] != "real" {
		t.Fatalf("专用号不应计入对账或补齐: %+v, called=%v", report, r.called)
	}
}
