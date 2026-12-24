package callback

import (
	"sort"
	"strings"
	"testing"
)

// buildFilter 是未导出函数，本文件必须用内部测试包 package callback 才能直接调用它——
// 本包既有测试文件多为 package callback_test，两者可以共存于同一目录。
//
// buildFilter 把 ListFilter 翻译成 WHERE 子句与参数切片，List 与 CountByFilter 共用它：
// 参数顺序若与占位符 ? 不一一对应，两个方法会一起静默返回错误数据，且互相对不出来。
// 本文件专盯这一点，不涉及任何 SQL 执行路径。

// 零值 ListFilter 不应产生任何附加条件，参数切片应为空。
func TestBuildFilterZeroValueHasNoConditions(t *testing.T) {
	where, args := buildFilter(ListFilter{})

	if strings.Contains(where, "AND") {
		t.Fatalf("零值 ListFilter 不应产生任何 AND 条件，实际 where = %q", where)
	}
	if strings.Count(where, "?") != 0 {
		t.Fatalf("零值 ListFilter 不应出现占位符，实际 where = %q", where)
	}
	if len(args) != 0 {
		t.Fatalf("零值 ListFilter 参数应为空，实际 = %v", args)
	}
}

// 只给 InfoType：应且只应产生 info_type 条件，参数为该值。
func TestBuildFilterInfoTypeOnly(t *testing.T) {
	where, args := buildFilter(ListFilter{InfoType: "authorized"})

	if !strings.Contains(where, "AND info_type = ?") {
		t.Fatalf("应含 info_type 条件，实际 where = %q", where)
	}
	if strings.Contains(where, "authorizer_appid") || strings.Contains(where, "process_status") {
		t.Fatalf("不应出现其他条件，实际 where = %q", where)
	}
	if len(args) != 1 || args[0] != "authorized" {
		t.Fatalf("args = %v, want [authorized]", args)
	}
}

// 只给 AuthorizerAppID：应且只应产生 authorizer_appid 条件，参数为该值。
func TestBuildFilterAuthorizerAppIDOnly(t *testing.T) {
	where, args := buildFilter(ListFilter{AuthorizerAppID: "wxappid001"})

	if !strings.Contains(where, "AND authorizer_appid = ?") {
		t.Fatalf("应含 authorizer_appid 条件，实际 where = %q", where)
	}
	if strings.Contains(where, "info_type = ?") || strings.Contains(where, "process_status") {
		t.Fatalf("不应出现其他条件，实际 where = %q", where)
	}
	if len(args) != 1 || args[0] != "wxappid001" {
		t.Fatalf("args = %v, want [wxappid001]", args)
	}
}

// 只给 Status：应且只应产生 process_status 条件，参数为该值。
func TestBuildFilterStatusOnly(t *testing.T) {
	status := StatusFailed
	where, args := buildFilter(ListFilter{Status: &status})

	if !strings.Contains(where, "AND process_status = ?") {
		t.Fatalf("应含 process_status 条件，实际 where = %q", where)
	}
	if strings.Contains(where, "info_type = ?") || strings.Contains(where, "authorizer_appid") {
		t.Fatalf("不应出现其他条件，实际 where = %q", where)
	}
	if len(args) != 1 || args[0] != status {
		t.Fatalf("args = %v, want [%v]", args, status)
	}
}

// Status 指向 0（StatusReceived，「已收到」这个合法状态）必须产生条件，
// 不能被误判成「未设置」——nil 才是「未设置」，指向 0 的指针不是。
func TestBuildFilterStatusZeroValueIsNotTreatedAsUnset(t *testing.T) {
	status := StatusReceived // == 0
	where, args := buildFilter(ListFilter{Status: &status})

	if !strings.Contains(where, "AND process_status = ?") {
		t.Fatalf("Status 指向 0 时仍应产生条件，实际 where = %q", where)
	}
	if len(args) != 1 || args[0] != status {
		t.Fatalf("args = %v, want [%v]", args, status)
	}
}

// TestBuildFilterArgsOrderMatchesPlaceholderOrder 是本次最重要的断言：三个条件
// 同时给出时，返回的参数切片顺序必须与 WHERE 子句里 ? 出现的顺序严格一致。
// 顺序错位会让 List/CountByFilter 把参数绑到错误的占位符上，静默返回错误数据，
// 且因为两个方法共用 buildFilter，总数与列表会一起错、彼此对不出来。
func TestBuildFilterArgsOrderMatchesPlaceholderOrder(t *testing.T) {
	status := StatusFailed
	f := ListFilter{
		InfoType:        "authorized",
		AuthorizerAppID: "wxappid001",
		Status:          &status,
	}
	where, args := buildFilter(f)

	if got := strings.Count(where, "?"); got != len(args) {
		t.Fatalf("占位符个数 = %d，参数个数 = %d，两者必须相等", got, len(args))
	}

	// 按各条件在 where 字符串中的出现位置排序，得到「参数应有的真实顺序」，
	// 再与 buildFilter 实际返回的 args 逐一比对。
	type condition struct {
		marker string
		value  any
	}
	conditions := []condition{
		{"info_type = ?", f.InfoType},
		{"authorizer_appid = ?", f.AuthorizerAppID},
		{"process_status = ?", *f.Status},
	}
	sort.Slice(conditions, func(i, j int) bool {
		return strings.Index(where, conditions[i].marker) < strings.Index(where, conditions[j].marker)
	})

	if len(args) != len(conditions) {
		t.Fatalf("args 长度 = %d, want %d", len(args), len(conditions))
	}
	for i, c := range conditions {
		if args[i] != c.value {
			t.Fatalf("args[%d] = %v, want %v（对应 where 中第 %d 个占位符 %q）", i, args[i], c.value, i, c.marker)
		}
	}
}

func TestReleaseCheckPreservesFailedResult(t *testing.T) {
	e := Event{Source: SourceAuthorizer, AuthorizerAppID: "wx5910277cae6fd970", MsgType: "text"}
	if e.canReclaim(StatusFailed) {
		t.Fatal("专用号失败流水不应被重复消息重置")
	}
	e.AuthorizerAppID = "real"
	if !e.canReclaim(StatusFailed) || e.canReclaim(StatusSucceeded) {
		t.Fatal("普通消息应只重试失败记录")
	}
}
