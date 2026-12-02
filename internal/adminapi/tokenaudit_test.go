package adminapi_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/component"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tokenaudit"
)

const tokenAuditPath = "/api/admin/v1/token-audit"

// auditItem 造一行审计流水。
func auditItem(id int64, caller string, code int) *tokenaudit.Item {
	return &tokenaudit.Item{
		ID: id,
		Record: tokenaudit.Record{
			Caller:      caller,
			CallerKind:  tokenaudit.CallerDownstream,
			ClientIP:    "10.0.0.7",
			UserAgent:   "okhttp/4.12.0",
			TokenKind:   tokenaudit.TokenAuthorizer,
			TargetAppID: "wx1234567890abcdef",
			Action:      tokenaudit.ActionIssue,
			ResultCode:  code,
			RequestID:   "req-1",
			CreatedAt:   time.Date(2026, 9, 12, 10, 0, 0, 0, time.UTC),
		},
	}
}

// id 必须以字符串出现：BIGINT 超出 JS 安全整数范围，出成数字前端会静默截断。
func TestTokenAuditListReturnsIDAsString(t *testing.T) {
	audit := &fakeTokenAudit{items: []*tokenaudit.Item{auditItem(9007199254740993, "order-service", 0)}}
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true, tokenAudit: audit})

	w := doAuthed(r, http.MethodGet, tokenAuditPath, "")
	e := decode(t, w)
	if e.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200, message = %s", e.Code, e.Message)
	}
	if !strings.Contains(w.Body.String(), `"id":"9007199254740993"`) {
		t.Fatalf("id 应以字符串出现，实际响应体 = %s", w.Body.String())
	}
}

// 不传时间段时 handler 必须补上默认窗口，而不是把零值传给仓储查全表。
func TestTokenAuditListAppliesDefaultTimeWindow(t *testing.T) {
	audit := &fakeTokenAudit{}
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true, tokenAudit: audit})

	if e := decode(t, doAuthed(r, http.MethodGet, tokenAuditPath, "")); e.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200", e.Code)
	}

	f := audit.lastFilter
	if f.Start.IsZero() || f.End.IsZero() {
		t.Fatalf("时间段必须有默认值，否则深翻页就是全表扫；实际 start=%v end=%v", f.Start, f.End)
	}
	if window := f.End.Sub(f.Start); window < 23*time.Hour || window > 25*time.Hour {
		t.Fatalf("默认窗口应约为 24 小时，实际 %v", window)
	}
}

// 只传 end 时仍要有下界 —— 无下界的 offset 深翻页在这张表上就是全表扫。
func TestTokenAuditListKeepsLowerBoundWhenOnlyEndGiven(t *testing.T) {
	audit := &fakeTokenAudit{}
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true, tokenAudit: audit})

	end := time.Date(2026, 9, 12, 12, 0, 0, 0, time.UTC)
	path := tokenAuditPath + "?end=" + end.Format(time.RFC3339)
	if e := decode(t, doAuthed(r, http.MethodGet, path, "")); e.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200", e.Code)
	}

	if audit.lastFilter.Start.IsZero() {
		t.Fatal("只传 end 时 start 仍必须有默认下界")
	}
	if !audit.lastFilter.End.Equal(end) {
		t.Fatalf("end 应原样传下去，实际 %v", audit.lastFilter.End)
	}
}

// 各筛选项都要如实传到仓储 —— 传丢了单看状态码看不出来。
func TestTokenAuditListPassesFiltersThrough(t *testing.T) {
	audit := &fakeTokenAudit{}
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true, tokenAudit: audit})

	path := tokenAuditPath + "?caller=order-service&target_appid=wx1234567890abcdef" +
		"&token_kind=2&action=1&result=failed"
	if e := decode(t, doAuthed(r, http.MethodGet, path, "")); e.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200", e.Code)
	}

	f := audit.lastFilter
	if f.Caller != "order-service" {
		t.Fatalf("caller 未传下去，实际 %q", f.Caller)
	}
	if f.TargetAppID != "wx1234567890abcdef" {
		t.Fatalf("target_appid 未传下去，实际 %q", f.TargetAppID)
	}
	if f.TokenKind == nil || *f.TokenKind != tokenaudit.TokenAuthorizer {
		t.Fatalf("token_kind 未传下去，实际 %v", f.TokenKind)
	}
	if f.Action == nil || *f.Action != tokenaudit.ActionIssue {
		t.Fatalf("action 未传下去，实际 %v", f.Action)
	}
	if f.OnlyFailed == nil || !*f.OnlyFailed {
		t.Fatalf("result=failed 应转成 OnlyFailed=true，实际 %v", f.OnlyFailed)
	}
}

// result=ok 要转成「只看成功」而不是不过滤——两者差一个字，结果完全不同。
func TestTokenAuditListResultOkMeansOnlySuccess(t *testing.T) {
	audit := &fakeTokenAudit{}
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true, tokenAudit: audit})

	if e := decode(t, doAuthed(r, http.MethodGet, tokenAuditPath+"?result=ok", "")); e.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200", e.Code)
	}
	if audit.lastFilter.OnlyFailed == nil || *audit.lastFilter.OnlyFailed {
		t.Fatalf("result=ok 应转成 OnlyFailed=false，实际 %v", audit.lastFilter.OnlyFailed)
	}
}

// 非法筛选值一律 400，不能默默当成「不过滤」放行。
func TestTokenAuditListRejectsBadFilters(t *testing.T) {
	cases := []struct {
		name  string
		query string
	}{
		{"token_kind 越界", "?token_kind=9"},
		{"token_kind 非数字", "?token_kind=abc"},
		{"action 越界", "?action=0"},
		{"result 非法值", "?result=maybe"},
		{"appid 格式非法", "?target_appid=" + strings.Repeat("x", 40)},
		{"start 非 RFC3339", "?start=2026-09-12"},
		{"end 非 RFC3339", "?end=昨天"},
		{"start 晚于 end", "?start=2026-09-12T12:00:00Z&end=2026-09-12T10:00:00Z"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newTestRouter(t, testEnv{initialized: true, loggedIn: true})
			e := decode(t, doAuthed(r, http.MethodGet, tokenAuditPath+tc.query, ""))
			if e.Code != http.StatusBadRequest {
				t.Fatalf("code = %d, want 400, message = %s", e.Code, e.Message)
			}
		})
	}
}

// limit 必须被夹在 [1, maxPageSize]；没夹住 fakeTokenAudit.List 会报错转 500。
func TestTokenAuditListClampsLimit(t *testing.T) {
	for _, q := range []string{"?limit=0", "?limit=99999", "?limit=abc"} {
		t.Run(q, func(t *testing.T) {
			r := newTestRouter(t, testEnv{initialized: true, loggedIn: true})
			if e := decode(t, doAuthed(r, http.MethodGet, tokenAuditPath+q, "")); e.Code != http.StatusOK {
				t.Fatalf("code = %d, want 200（limit 未夹取值），message = %s", e.Code, e.Message)
			}
		})
	}
}

// 生效的时间段要回给前端，否则界面说不清「你现在看的是哪一段」。
func TestTokenAuditListEchoesEffectiveRange(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true})

	e := decode(t, doAuthed(r, http.MethodGet, tokenAuditPath, ""))
	var data struct {
		Start string `json:"start"`
		End   string `json:"end"`
	}
	if err := json.Unmarshal(e.Data, &data); err != nil {
		t.Fatalf("解 data 失败: %v", err)
	}
	if data.Start == "" || data.End == "" {
		t.Fatalf("应回显生效的时间段，实际 start=%q end=%q", data.Start, data.End)
	}
}

// 未登录不得看审计流水。
func TestTokenAuditListRequiresAuth(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: true})

	w := doAuthed(r, http.MethodGet, tokenAuditPath, "")
	if e := decode(t, w); e.Code != http.StatusUnauthorized {
		t.Fatalf("code = %d, want 401", e.Code)
	}
}

// 人工作废成功要留痕，caller 取管理员用户名而不是 unknown。
func TestForceRefreshRecordsAudit(t *testing.T) {
	sink := &auditSink{}
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true, auditSink: sink})

	if e := decode(t, doAuthed(r, http.MethodPost, componentTokenRefreshPath, "")); e.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200", e.Code)
	}

	if len(sink.got) != 1 {
		t.Fatalf("应留下 1 条审计，实际 %d 条", len(sink.got))
	}
	rec := sink.got[0]
	if rec.CallerKind != tokenaudit.CallerAdmin {
		t.Fatalf("caller_kind 应为管理员，实际 %d", rec.CallerKind)
	}
	if rec.Caller == "" || rec.Caller == tokenaudit.CallerUnknown {
		t.Fatalf("caller 应是管理员用户名，实际 %q", rec.Caller)
	}
	if rec.Action != tokenaudit.ActionForceRefresh {
		t.Fatalf("action 应为人工作废重取，实际 %d", rec.Action)
	}
	if rec.TokenKind != tokenaudit.TokenComponent {
		t.Fatalf("token_kind 应为服务商，实际 %d", rec.TokenKind)
	}
	if rec.ResultCode != 0 {
		t.Fatalf("成功时 result_code 应为 0，实际 %d", rec.ResultCode)
	}
}

// 授权方那条要把 appid 记进 target_appid。
func TestForceRefreshAuthorizerRecordsAppID(t *testing.T) {
	sink := &auditSink{}
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true, auditSink: sink})

	if e := decode(t, doAuthed(r, http.MethodPost, authorizerTokenRefreshPath, "")); e.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200", e.Code)
	}
	if len(sink.got) != 1 {
		t.Fatalf("应留下 1 条审计，实际 %d 条", len(sink.got))
	}
	if got := sink.got[0].TargetAppID; got != "wx1234567890abcdef" {
		t.Fatalf("target_appid = %q, want wx1234567890abcdef", got)
	}
}

// 失败的作废尝试同样要留痕，且 result_code 必须与调用方实际收到的状态码一致。
//
// [重要] 这条盯的是 tokenFailStatus 的两个消费者别漂移：响应走 tokenFail，
// 审计走 recordForceRefresh，两者读同一个函数才对得上账。
func TestForceRefreshRecordsFailureWithMatchingStatus(t *testing.T) {
	sink := &auditSink{}
	tokens := &fakeTokens{err: component.ErrTicketNotReady}
	r := newTestRouter(t, testEnv{
		initialized: true, loggedIn: true, tokens: tokens, auditSink: sink,
	})

	e := decode(t, doAuthed(r, http.MethodPost, componentTokenRefreshPath, ""))
	if e.Code != http.StatusConflict {
		t.Fatalf("code = %d, want 409", e.Code)
	}
	if len(sink.got) != 1 {
		t.Fatalf("失败也应留痕，实际 %d 条", len(sink.got))
	}
	rec := sink.got[0]
	if rec.ResultCode != e.Code {
		t.Fatalf("审计 result_code = %d，与调用方收到的 %d 对不上", rec.ResultCode, e.Code)
	}
	if rec.FailReason == "" {
		t.Fatal("失败时 fail_reason 不应为空")
	}
}

// 未知故障走 500 那一支时，审计要退回错误原文，不能留一个空的 fail_reason。
func TestForceRefreshRecordsUnknownFailureReason(t *testing.T) {
	sink := &auditSink{}
	tokens := &fakeTokens{err: errors.New("数据库连接断了")}
	r := newTestRouter(t, testEnv{
		initialized: true, loggedIn: true, tokens: tokens, auditSink: sink,
	})

	e := decode(t, doAuthed(r, http.MethodPost, componentTokenRefreshPath, ""))
	if e.Code != http.StatusInternalServerError {
		t.Fatalf("code = %d, want 500", e.Code)
	}
	if len(sink.got) != 1 {
		t.Fatalf("应留下 1 条审计，实际 %d 条", len(sink.got))
	}
	if !strings.Contains(sink.got[0].FailReason, "数据库连接断了") {
		t.Fatalf("500 那一支应退回错误原文，实际 fail_reason = %q", sink.got[0].FailReason)
	}
}
