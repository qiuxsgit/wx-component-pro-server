package main

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"testing"
)

// normalizeAppIDs 把 nil 与空切片视为等价，且排序后比较——比对函数内部已排序，
// 这里只是让「期望值」写起来不必操心顺序。
func normalizeAppIDs(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	out := append([]string(nil), s...)
	sort.Strings(out)
	return out
}

// diffAuthorizerAppIDs 是纯函数——不做任何 I/O，这是本任务唯一能在无环境下真正验证的部分。
// 用例特意让 wxOnly / localOnly 的期望值彼此不同（不对称），这样如果实现把两个方向
// 弄反（"微信有本地无" 与 "本地有微信无" 互换），下面的断言会红。
//
// [重要] 全部断言比对**实际元素**而非数量：这条命令的输出会被运维照单执行，
// "哪几个 appid 需要商户重新授权"错一个都是不可逆的凭据丢失。
func TestDiffAuthorizerAppIDs(t *testing.T) {
	cases := []struct {
		name               string
		wx, cred, profile  []string
		wantWxOnly         []string
		wantLocalOnly      []string
		wantMissingProfile []string
		wantBoth           int
	}{
		{
			name: "全空",
		},
		{
			name:       "本地无凭据_全部计入需要重新授权",
			wx:         []string{"wx1", "wx2"},
			wantWxOnly: []string{"wx1", "wx2"},
		},
		{
			name:               "微信为空_全部计入本地独有",
			cred:               []string{"loc1", "loc2"},
			wantLocalOnly:      []string{"loc1", "loc2"},
			wantMissingProfile: []string{"loc1", "loc2"},
		},
		{
			name:               "完全重合",
			wx:                 []string{"a", "b"},
			cred:               []string{"b", "a"},
			wantBoth:           2,
			wantMissingProfile: []string{"a", "b"},
		},
		{
			name:               "完全不相交",
			wx:                 []string{"wx1"},
			cred:               []string{"loc1"},
			profile:            []string{"loc1"},
			wantWxOnly:         []string{"wx1"},
			wantLocalOnly:      []string{"loc1"},
			wantMissingProfile: nil,
		},
		{
			// 各入参都含重复 appid：不应重复计数，也不应把重复项错误分组。
			name:               "有重复项不应重复计数",
			wx:                 []string{"a", "a", "b", "b", "b"},
			cred:               []string{"a", "a", "c"},
			profile:            []string{"a", "a"},
			wantWxOnly:         []string{"b"},
			wantLocalOnly:      []string{"c"},
			wantMissingProfile: []string{"c"},
			wantBoth:           1,
		},
		{
			// [重要] 这是 C1 的回归用例：存量迁移只写 authorizer_token，
			// authorizer（账号信息）表一行都没有。凭据全在，绝不能有任何一个 appid
			// 被列进"需要商户重新授权"——那会让全量存量商户重授权一遍。
			name:               "迁移后账号信息表为空_不得误报需要重新授权",
			wx:                 []string{"wxA", "wxB", "wxC"},
			cred:               []string{"wxA", "wxB", "wxC"},
			profile:            nil,
			wantWxOnly:         nil,
			wantLocalOnly:      nil,
			wantMissingProfile: []string{"wxA", "wxB", "wxC"},
			wantBoth:           3,
		},
		{
			// 三类必须能同时、互不串台地出现：
			// gone 丢了凭据（真的要重新授权）、half 有凭据缺账号信息（只需补拉）、
			// stale 有凭据但微信侧已无（建议核实）、ok 一切正常。
			name:               "三类同时出现且互不串台",
			wx:                 []string{"gone", "half", "ok"},
			cred:               []string{"half", "ok", "stale"},
			profile:            []string{"ok", "stale"},
			wantWxOnly:         []string{"gone"},
			wantLocalOnly:      []string{"stale"},
			wantMissingProfile: []string{"half"},
			wantBoth:           2,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := diffAuthorizerAppIDs(tc.wx, tc.cred, tc.profile)
			if !reflect.DeepEqual(normalizeAppIDs(got.WxOnly), normalizeAppIDs(tc.wantWxOnly)) {
				t.Fatalf("WxOnly（需要商户重新授权） = %v, want %v", got.WxOnly, tc.wantWxOnly)
			}
			if !reflect.DeepEqual(normalizeAppIDs(got.LocalOnly), normalizeAppIDs(tc.wantLocalOnly)) {
				t.Fatalf("LocalOnly（建议核实） = %v, want %v", got.LocalOnly, tc.wantLocalOnly)
			}
			if !reflect.DeepEqual(normalizeAppIDs(got.MissingProfile), normalizeAppIDs(tc.wantMissingProfile)) {
				t.Fatalf("MissingProfile（可后续补拉账号信息） = %v, want %v", got.MissingProfile, tc.wantMissingProfile)
			}
			if got.Both != tc.wantBoth {
				t.Fatalf("Both = %d, want %d", got.Both, tc.wantBoth)
			}
		})
	}
}

// 账号信息行的有无绝不能影响"需要商户重新授权"的判定：只要凭据在，
// 无论 authorizer 表是空、是全、还是部分，WxOnly 都必须一个不多。
// 这条断言直接盯住 C1 的根因——判据用错表。
func TestDiffAuthorizerAppIDsProfileTableNeverAffectsReauthGroup(t *testing.T) {
	wx := []string{"wx1", "wx2", "wx3"}
	cred := []string{"wx1", "wx2"} // wx3 真的丢了凭据

	for _, profile := range [][]string{
		nil,
		{"wx1"},
		{"wx1", "wx2"},
		{"wx1", "wx2", "wx3"},
	} {
		got := diffAuthorizerAppIDs(wx, cred, profile)
		if !reflect.DeepEqual(normalizeAppIDs(got.WxOnly), []string{"wx3"}) {
			t.Fatalf("profile=%v 时 WxOnly = %v, want [wx3]——账号信息表不得参与重新授权判定", profile, got.WxOnly)
		}
		if got.Both != 2 {
			t.Fatalf("profile=%v 时 Both = %d, want 2", profile, got.Both)
		}
	}
}

// fakeAuthorizerLister 是 authorizerLister 的手写 fake（项目规则：不引入 mock 框架）。
// pages 按调用顺序依次返回；调用次数超过 len(pages) 时返回空切片，模拟微信"翻到头了"。
type fakeAuthorizerLister struct {
	pages [][]string
	err   error
	calls []struct{ offset, count int }
}

func (f *fakeAuthorizerLister) GetAuthorizerList(_ context.Context, _, _ string, offset, count int) ([]string, int, error) {
	f.calls = append(f.calls, struct{ offset, count int }{offset, count})
	if f.err != nil {
		return nil, 0, f.err
	}
	idx := len(f.calls) - 1
	if idx >= len(f.pages) {
		return nil, 0, nil
	}
	return f.pages[idx], 0, nil
}

func TestFetchAllAuthorizerAppIDsPaginatesUntilShortPage(t *testing.T) {
	f := &fakeAuthorizerLister{
		pages: [][]string{
			{"a1", "a2"}, // 满页（pageSize=2）
			{"a3"},       // 不足一页 —— 最后一页，必须停止翻页
		},
	}

	got, err := fetchAllAuthorizerAppIDs(context.Background(), f, "tok", "wxcomp", 2, 10)
	if err != nil {
		t.Fatalf("fetchAllAuthorizerAppIDs() error = %v", err)
	}
	want := []string{"a1", "a2", "a3"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got = %v, want %v", got, want)
	}
	if len(f.calls) != 2 {
		t.Fatalf("调用次数 = %d, want 2", len(f.calls))
	}
	if f.calls[0].offset != 0 || f.calls[1].offset != 2 {
		t.Fatalf("offset 序列不对: %+v", f.calls)
	}
}

func TestFetchAllAuthorizerAppIDsStopsOnEmptyPage(t *testing.T) {
	f := &fakeAuthorizerLister{
		pages: [][]string{{}}, // 第一页就是空
	}
	got, err := fetchAllAuthorizerAppIDs(context.Background(), f, "tok", "wxcomp", 500, 10)
	if err != nil {
		t.Fatalf("fetchAllAuthorizerAppIDs() error = %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("got = %v, want empty", got)
	}
	if len(f.calls) != 1 {
		t.Fatalf("调用次数 = %d, want 1（返回 0 条必须立即结束，不应再继续翻页）", len(f.calls))
	}
}

// 分页不能靠"总数"字段判断结束：模拟微信接口异常、永远返回满页的场景，
// 必须在触到 maxPages 安全阀后报错退出，而不是死循环。
func TestFetchAllAuthorizerAppIDsGuardsAgainstRunaway(t *testing.T) {
	f := &fakeAuthorizerLister{
		pages: [][]string{
			{"a", "b"}, {"c", "d"}, {"e", "f"}, {"g", "h"},
		},
	}
	_, err := fetchAllAuthorizerAppIDs(context.Background(), f, "tok", "wxcomp", 2, 3)
	if err == nil {
		t.Fatal("期望在超过安全上限后报错，实际未报错——存在死循环风险")
	}
	if len(f.calls) != 3 {
		t.Fatalf("调用次数 = %d, want 3（应在触到上限时停止，不再继续翻页）", len(f.calls))
	}
}

func TestFetchAllAuthorizerAppIDsPropagatesError(t *testing.T) {
	wantErr := errors.New("boom")
	f := &fakeAuthorizerLister{err: wantErr}
	_, err := fetchAllAuthorizerAppIDs(context.Background(), f, "tok", "wxcomp", 500, 10)
	if err == nil || !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want wraps %v", err, wantErr)
	}
}

// fakeLocalReader 是 localAuthorizerReader 的手写 fake（项目规则：不引入 mock 框架）。
// 两份列表刻意给成完全不同的内容，接错表立刻暴露。
type fakeLocalReader struct {
	credentials []string
	profiles    []string
	credErr     error
	profileErr  error
}

func (f *fakeLocalReader) ListAppIDsWithRefreshToken(context.Context) ([]string, error) {
	return f.credentials, f.credErr
}

func (f *fakeLocalReader) ListAppIDs(context.Context) ([]string, error) {
	return f.profiles, f.profileErr
}

// [重要] 这是 C1 的接线回归用例。比对逻辑本身是对的，出事的是**喂进去哪张表**：
// 存量迁移 admin-cli import-legacy 只写 authorizer_token，跑完后 authorizer 表 0 行。
// 此刻对账若拿账号信息表当"本地有没有这个授权方"的判据，就会把全部存量商户
// 列进"需要商户重新授权"——不可逆的凭据丢失，且运维没有第二个信息源去质疑它。
func TestReconcileAuthorizersUsesCredentialTableAsPresenceCriterion(t *testing.T) {
	local := &fakeLocalReader{
		credentials: []string{"wxA", "wxB", "wxC"}, // 存量凭据全在
		profiles:    nil,                           // 账号信息表一行都没有
	}

	diff, state, err := reconcileAuthorizers(context.Background(), []string{"wxA", "wxB", "wxC"}, local)
	if err != nil {
		t.Fatalf("reconcileAuthorizers() error = %v", err)
	}
	if len(diff.WxOnly) != 0 {
		t.Fatalf("需要商户重新授权 = %v, want 空——凭据全在，账号信息表为空不构成需要重新授权", diff.WxOnly)
	}
	if diff.Both != 3 {
		t.Fatalf("Both = %d, want 3", diff.Both)
	}
	if !reflect.DeepEqual(normalizeAppIDs(diff.MissingProfile), []string{"wxA", "wxB", "wxC"}) {
		t.Fatalf("可后续补拉账号信息 = %v, want [wxA wxB wxC]", diff.MissingProfile)
	}
	// 两份列表不可对调：凭据列表必须来自 ListAppIDsWithRefreshToken。
	if !reflect.DeepEqual(state.credentialAppIDs, local.credentials) {
		t.Fatalf("credentialAppIDs = %v, want %v", state.credentialAppIDs, local.credentials)
	}
	if len(state.profileAppIDs) != 0 {
		t.Fatalf("profileAppIDs = %v, want 空", state.profileAppIDs)
	}
}

// 真正丢了凭据的账号才进"需要商户重新授权"，且不受账号信息表影响。
func TestReconcileAuthorizersReportsOnlyCredentialLossAsReauth(t *testing.T) {
	local := &fakeLocalReader{
		credentials: []string{"kept"},
		profiles:    []string{"kept", "lost"}, // lost 有账号信息行，但凭据没了
	}

	diff, _, err := reconcileAuthorizers(context.Background(), []string{"kept", "lost"}, local)
	if err != nil {
		t.Fatalf("reconcileAuthorizers() error = %v", err)
	}
	if !reflect.DeepEqual(normalizeAppIDs(diff.WxOnly), []string{"lost"}) {
		t.Fatalf("需要商户重新授权 = %v, want [lost]（有账号信息行不代表凭据还在）", diff.WxOnly)
	}
	if diff.Both != 1 {
		t.Fatalf("Both = %d, want 1", diff.Both)
	}
}

// 读本地列表失败必须冒泡：静默当成空集会把全部微信侧账号报成需要重新授权。
func TestReconcileAuthorizersPropagatesReadErrors(t *testing.T) {
	wantErr := errors.New("db down")

	for _, tc := range []struct {
		name  string
		local *fakeLocalReader
	}{
		{"凭据列表读失败", &fakeLocalReader{credErr: wantErr}},
		{"账号信息列表读失败", &fakeLocalReader{profileErr: wantErr}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := reconcileAuthorizers(context.Background(), []string{"wx1"}, tc.local)
			if err == nil || !errors.Is(err, wantErr) {
				t.Fatalf("err = %v, want wraps %v", err, wantErr)
			}
		})
	}
}
