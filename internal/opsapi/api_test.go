package opsapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/accesskey"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaclient"
	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/opsapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/router"
)

const testOpsToken = "ops-secret-token"

func init() { gin.SetMode(gin.TestMode) }

// fakePruner 记下 handler 传下来的参数，并可被指定为恒失败。
type fakePruner struct {
	deleted   int
	truncated bool
	err       error

	called     int
	lastBefore time.Time
	lastBatch  int
	lastMax    int
}

func (f *fakePruner) Prune(_ context.Context, before time.Time, batchSize, maxRows int) (int, bool, error) {
	f.called++
	f.lastBefore, f.lastBatch, f.lastMax = before, batchSize, maxRows
	return f.deleted, f.truncated, f.err
}

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// newOpsRouter 走 router.New 装配，顺带验证 /ops 真的挂上了。
func newOpsRouter(token string, pruner opsapi.AuditPruner) *gin.Engine {
	var api *opsapi.API
	if token != "" {
		api = opsapi.New(opsapi.Deps{Token: token, TokenAudit: pruner, Logger: quietLogger()})
	}
	return router.New(router.Deps{Logger: quietLogger(), Ops: api})
}

type envelope struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func doPrune(r *gin.Engine, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/ops/token-audit/prune", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set(opsapi.TokenHeader, token)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func decode(t *testing.T, w *httptest.ResponseRecorder) envelope {
	t.Helper()
	var e envelope
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil {
		t.Fatalf("解信封失败: %v, body = %s", err, w.Body.String())
	}
	return e
}

// 未配 OPS_TOKEN 时整组不注册：路由压根不存在，回 404 而不是 401。
//
// [重要] 这条盯的是「没配密钥不等于不鉴权」。若哪天有人把它改成「没配就放行」，
// 本用例会立刻红 —— 那等于把删审计数据的能力开给全网。
func TestOpsGroupNotRegisteredWithoutToken(t *testing.T) {
	r := newOpsRouter("", &fakePruner{})

	w := doPrune(r, "", `{"days":30}`)
	if w.Code != http.StatusNotFound {
		t.Fatalf("未配密钥时路由应不存在（404），实际 HTTP %d, body = %s", w.Code, w.Body.String())
	}
}

// 令牌不符一律 401，且不能把收到的 token 回显出去。
func TestPruneRejectsBadToken(t *testing.T) {
	cases := []struct {
		name  string
		token string
	}{
		{"完全不带", ""},
		{"值不对", "wrong-token"},
		{"前缀正确但被截断", testOpsToken[:5]},
		{"多了后缀", testOpsToken + "x"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pruner := &fakePruner{}
			r := newOpsRouter(testOpsToken, pruner)

			w := doPrune(r, tc.token, `{"days":30}`)
			if e := decode(t, w); e.Code != http.StatusUnauthorized {
				t.Fatalf("code = %d, want 401, message = %s", e.Code, e.Message)
			}
			if pruner.called != 0 {
				t.Fatalf("鉴权失败时不该碰仓储，实际被调用 %d 次", pruner.called)
			}
			if tc.token != "" && strings.Contains(w.Body.String(), tc.token) {
				t.Fatalf("响应体不该回显收到的令牌: %s", w.Body.String())
			}
		})
	}
}

// days 必传，不设默认值：删数据的接口，保留期该由调用方写明。
func TestPruneRequiresDays(t *testing.T) {
	pruner := &fakePruner{}
	r := newOpsRouter(testOpsToken, pruner)

	if e := decode(t, doPrune(r, testOpsToken, `{}`)); e.Code != http.StatusBadRequest {
		t.Fatalf("code = %d, want 400", e.Code)
	}
	if pruner.called != 0 {
		t.Fatalf("days 缺失时不该删任何东西，实际被调用 %d 次", pruner.called)
	}
}

// days 越界一律 400，绝不「夹到边界继续删」—— 那会把手滑变成真删除。
func TestPruneRejectsOutOfRangeDays(t *testing.T) {
	for _, body := range []string{`{"days":0}`, `{"days":-5}`, `{"days":3651}`} {
		t.Run(body, func(t *testing.T) {
			pruner := &fakePruner{}
			r := newOpsRouter(testOpsToken, pruner)

			if e := decode(t, doPrune(r, testOpsToken, body)); e.Code != http.StatusBadRequest {
				t.Fatalf("code = %d, want 400", e.Code)
			}
			if pruner.called != 0 {
				t.Fatalf("越界时不该删任何东西，实际被调用 %d 次", pruner.called)
			}
		})
	}
}

// days 也能走 query 传：定时任务平台各有各的习惯。
func TestPruneAcceptsDaysFromQuery(t *testing.T) {
	pruner := &fakePruner{deleted: 7}
	r := newOpsRouter(testOpsToken, pruner)

	req := httptest.NewRequest(http.MethodPost, "/ops/token-audit/prune?days=30", nil)
	req.Header.Set(opsapi.TokenHeader, testOpsToken)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if e := decode(t, w); e.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200, message = %s", e.Code, e.Message)
	}
	if pruner.called != 1 {
		t.Fatalf("应调用仓储 1 次，实际 %d 次", pruner.called)
	}
}

// before 必须是「now - days」，算错方向会把新数据删掉、老数据留着。
func TestPruneComputesCutoffFromDays(t *testing.T) {
	pruner := &fakePruner{}
	r := newOpsRouter(testOpsToken, pruner)

	before := time.Now()
	if e := decode(t, doPrune(r, testOpsToken, `{"days":30}`)); e.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200", e.Code)
	}

	want := before.AddDate(0, 0, -30)
	if diff := pruner.lastBefore.Sub(want); diff < -time.Minute || diff > time.Minute {
		t.Fatalf("截止时刻应约为 30 天前（%v），实际 %v", want, pruner.lastBefore)
	}
	if !pruner.lastBefore.Before(time.Now()) {
		t.Fatal("截止时刻必须在过去，否则会删掉刚写入的流水")
	}
}

// 分批参数要真的传下去：一次性删光会长时间锁表。
func TestPrunePassesBatchLimits(t *testing.T) {
	pruner := &fakePruner{}
	r := newOpsRouter(testOpsToken, pruner)

	if e := decode(t, doPrune(r, testOpsToken, `{"days":30}`)); e.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200", e.Code)
	}
	if pruner.lastBatch <= 0 || pruner.lastBatch > 10000 {
		t.Fatalf("分批大小不合理：%d", pruner.lastBatch)
	}
	if pruner.lastMax <= 0 {
		t.Fatalf("单次上限必须为正，实际 %d", pruner.lastMax)
	}
}

// truncated 要如实回给调用方：它是「下次还得再来一趟」的唯一信号。
func TestPruneReportsTruncated(t *testing.T) {
	pruner := &fakePruner{deleted: 1_000_000, truncated: true}
	r := newOpsRouter(testOpsToken, pruner)

	e := decode(t, doPrune(r, testOpsToken, `{"days":30}`))
	if e.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200", e.Code)
	}

	var data struct {
		Deleted   int  `json:"deleted"`
		Truncated bool `json:"truncated"`
	}
	if err := json.Unmarshal(e.Data, &data); err != nil {
		t.Fatalf("解 data 失败: %v", err)
	}
	if data.Deleted != 1_000_000 {
		t.Fatalf("deleted = %d, want 1000000", data.Deleted)
	}
	if !data.Truncated {
		t.Fatal("truncated 应为 true —— 没有它，定时任务不知道还得再来一趟")
	}
}

// 仓储失败转 500。
func TestPruneReportsRepositoryFailure(t *testing.T) {
	pruner := &fakePruner{err: errors.New("表锁住了")}
	r := newOpsRouter(testOpsToken, pruner)

	if e := decode(t, doPrune(r, testOpsToken, `{"days":30}`)); e.Code != http.StatusInternalServerError {
		t.Fatalf("code = %d, want 500", e.Code)
	}
}

func TestRunPublishDue(t *testing.T) {
	const key, secret = "ak_test", "12345678901234567890123456789012"
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		body, err := io.ReadAll(r.Body)
		sig, e := accesskey.Parse(r.Header, time.Now())
		if err != nil || e != nil || sig.Key != key || !sig.Verify(r, body, secret) || string(body) != "{}" || r.URL.String() != "/internal/oa/publish/run-due" || r.Method != "POST" || r.Header.Get(opsapi.TokenHeader) != "" {
			t.Error("invalid signed trigger")
		}
		_, _ = w.Write([]byte(`{"mode":"external","due":43,"claimed":42,"failed":1,"backlog":0}`))
	}))
	defer upstream.Close()
	oa, err := oaclient.New(upstream.URL, key, secret)
	if err != nil {
		t.Fatal(err)
	}
	api := opsapi.New(opsapi.Deps{Token: testOpsToken, Logger: quietLogger(), RunPublishDue: oa.RunPublishDue})
	r := router.New(router.Deps{Logger: quietLogger(), Ops: api})
	for _, token := range []string{"", "bad", testOpsToken} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/ops/official-publish-jobs/run-due", strings.NewReader(`{"mode":"external"}`))
		req.Header.Set(opsapi.TokenHeader, token)
		r.ServeHTTP(w, req)
		if token != testOpsToken {
			if decode(t, w).Code != 401 {
				t.Fatal(w.Code)
			}
		} else if w.Code != 200 || !strings.Contains(w.Body.String(), `"claimed":42`) {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if calls != 1 {
		t.Fatal(calls)
	}
}
