package tokenaudit

import (
	"strings"
	"testing"
	"time"
)

// buildFilter 与 truncate 都是未导出的，本文件必须用内部测试包 package tokenaudit
// 才能直接调用它们——本包既有测试多为 package tokenaudit_test，两者可共存于同一目录。
//
// buildFilter 把 ListFilter 翻译成 WHERE 子句与参数切片，List 与 CountByFilter 共用它：
// 参数顺序若与占位符 ? 不一一对应，两个方法会一起静默返回错误数据，且互相对不出来。
// 本文件专盯这一点，不涉及任何 SQL 执行路径。

// 零值 ListFilter 不应产生任何附加条件。
func TestBuildFilterZeroValueHasNoConditions(t *testing.T) {
	where, args := buildFilter(ListFilter{})

	if strings.Contains(where, "AND") {
		t.Fatalf("零值 ListFilter 不应产生 AND 条件，实际 where = %q", where)
	}
	if len(args) != 0 {
		t.Fatalf("零值 ListFilter 不应产生参数，实际 args = %v", args)
	}
}

// 占位符个数必须与参数个数严格相等——这是 List/CountByFilter 一起出错的唯一诱因。
func TestBuildFilterPlaceholderCountMatchesArgs(t *testing.T) {
	kind := TokenAuthorizer
	act := ActionIssue
	failed := true
	start := time.Date(2026, 9, 11, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 9, 12, 0, 0, 0, 0, time.UTC)

	cases := []struct {
		name string
		f    ListFilter
	}{
		{"只筛 caller", ListFilter{Caller: "order-service"}},
		{"只筛 appid", ListFilter{TargetAppID: "wxabc"}},
		{"只筛令牌类型", ListFilter{TokenKind: &kind}},
		{"只筛动作", ListFilter{Action: &act}},
		{"只筛时间段", ListFilter{Start: start, End: end}},
		{"只筛起点", ListFilter{Start: start}},
		{"只筛终点", ListFilter{End: end}},
		{"全维度", ListFilter{
			Caller: "order-service", TargetAppID: "wxabc",
			TokenKind: &kind, Action: &act, OnlyFailed: &failed,
			Start: start, End: end,
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			where, args := buildFilter(tc.f)
			if n := strings.Count(where, "?"); n != len(args) {
				t.Fatalf("占位符 %d 个与参数 %d 个不匹配\nwhere = %q\nargs = %v",
					n, len(args), where, args)
			}
		})
	}
}

// 参数顺序必须与占位符出现顺序一致。
func TestBuildFilterArgOrderMatchesPlaceholderOrder(t *testing.T) {
	kind := TokenAuthorizer
	act := ActionForceRefresh
	start := time.Date(2026, 9, 11, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 9, 12, 0, 0, 0, 0, time.UTC)

	where, args := buildFilter(ListFilter{
		Caller: "svc", TargetAppID: "wxabc",
		TokenKind: &kind, Action: &act,
		Start: start, End: end,
	})

	want := []any{"svc", "wxabc", kind, act, start, end}
	if len(args) != len(want) {
		t.Fatalf("参数个数应为 %d，实际 %d（where = %q）", len(want), len(args), where)
	}
	for i := range want {
		if args[i] != want[i] {
			t.Fatalf("第 %d 个参数应为 %v，实际 %v\nwhere = %q", i, want[i], args[i], where)
		}
	}
}

// OnlyFailed 走字面量而非占位符：true/false 分别对应两个方向的比较，不能搞反。
func TestBuildFilterOnlyFailedUsesLiteralComparison(t *testing.T) {
	yes, no := true, false

	whereFailed, argsFailed := buildFilter(ListFilter{OnlyFailed: &yes})
	if !strings.Contains(whereFailed, "result_code <> 0") {
		t.Fatalf("只看失败应筛 result_code <> 0，实际 where = %q", whereFailed)
	}
	if len(argsFailed) != 0 {
		t.Fatalf("OnlyFailed 不应产生参数，实际 args = %v", argsFailed)
	}

	whereOK, _ := buildFilter(ListFilter{OnlyFailed: &no})
	if !strings.Contains(whereOK, "result_code = 0") {
		t.Fatalf("只看成功应筛 result_code = 0，实际 where = %q", whereOK)
	}
	if strings.Contains(whereOK, "<>") {
		t.Fatalf("只看成功不应出现 <>，实际 where = %q", whereOK)
	}
}

// action 是 MySQL 关键字家族里的词，必须带反引号，否则某些版本会语法报错。
func TestBuildFilterQuotesActionColumn(t *testing.T) {
	act := ActionFetch
	where, _ := buildFilter(ListFilter{Action: &act})

	if !strings.Contains(where, "`action`") {
		t.Fatalf("action 列必须加反引号，实际 where = %q", where)
	}
}

// 时间段是半开区间 [Start, End)：闭区间会让相邻两页在边界毫秒上重复出同一行。
func TestBuildFilterUsesHalfOpenTimeRange(t *testing.T) {
	start := time.Date(2026, 9, 11, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 9, 12, 0, 0, 0, 0, time.UTC)
	where, _ := buildFilter(ListFilter{Start: start, End: end})

	if !strings.Contains(where, "created_at >= ?") {
		t.Fatalf("起点应为闭端 >=，实际 where = %q", where)
	}
	if !strings.Contains(where, "created_at < ?") || strings.Contains(where, "created_at <= ?") {
		t.Fatalf("终点应为开端 <，实际 where = %q", where)
	}
}

// truncate 必须按 rune 切：按字节切会在多字节字符中间断开，产生非法 UTF-8，
// 被严格模式的 MySQL 拒收会连累整批审计一起丢。
func TestTruncateCutsByRuneNotByte(t *testing.T) {
	got := truncate("中文中文中文", 2)

	if got != "中文" {
		t.Fatalf("应按字符截断成 \"中文\"，实际 %q", got)
	}
	if len(got) != 6 {
		t.Fatalf("截断结果应是完整的 2 个中文字符（6 字节），实际 %d 字节", len(got))
	}
}

// 未超长的字符串必须原样返回，不该有任何改动。
func TestTruncateLeavesShortStringsAlone(t *testing.T) {
	if got := truncate("order-service", maxCaller); got != "order-service" {
		t.Fatalf("未超长应原样返回，实际 %q", got)
	}
}

// 插入语句的列数与占位符个数必须一致，否则整批落库在运行期才会炸。
func TestInsertColumnCountMatchesPlaceholders(t *testing.T) {
	cols := strings.Count(insertColumns, ",") + 1
	holes := strings.Count(rowPlaceholders, "?")

	if cols != holes {
		t.Fatalf("insertColumns 有 %d 列，rowPlaceholders 有 %d 个占位符", cols, holes)
	}
}
