package adminapi_test

import (
	"errors"
	"net/http"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
)

// TestReplayCallbackEventMapsServerFaultTo500 是修复 2 的守门测试。
//
// Replayer(ctx) 取管线失败时，除了「系统尚未初始化」（bootstrap.ErrNotInitialized）
// 外还可能是读库失败、或主密钥被轮换导致的装配失败 —— 这些都是真实的服务端故障，
// 必须走 httpx.Fail（记录 slog.Error）返回 500，而不是被一律揉进 409 且用不记
// 日志的 ErrorL 悄悄吞掉。
func TestReplayCallbackEventMapsServerFaultTo500(t *testing.T) {
	event := &callback.Event{
		ID:           4001,
		InfoType:     "component_verify_ticket",
		RawEncrypted: "fake-ciphertext",
	}
	r := newTestRouter(t, testEnv{
		initialized:    true,
		loggedIn:       true,
		callbackEvents: []*callback.Event{event},
		// 非 ErrNotInitialized 的错误：模拟「已初始化但装配仍失败」。
		replayerErr: errors.New("systemconfig: 读库失败"),
	})

	e := decode(t, doAuthed(r, http.MethodPost,
		"/api/admin/v1/platform/callback-events/4001/replay", ""))
	if e.Code != http.StatusInternalServerError {
		t.Fatalf("code = %d, want 500", e.Code)
	}
}

// TestReplayCallbackEventNotFoundBeforeGettingPipeline 是修复 3（次序修正）的
// 守门测试：重放一个不存在的 id，必须先命中「流水不存在」的 404，
// 而不是取管线失败的 409/500 —— GetByID 不需要管线，理应先查。
//
// 原用例用「未初始化」来制造取管线失败，现已不可行：auth 分组前面加了就绪门，
// 未初始化的实例整组回 403，请求根本进不到 handler。改用同一条路径上的另一种
// 失败（装配失败）来驱动，被证明的性质完全一样：先查流水，再取管线。
func TestReplayCallbackEventNotFoundBeforeGettingPipeline(t *testing.T) {
	r := newTestRouter(t, testEnv{
		initialized: true,
		loggedIn:    true,
		// 取管线必失败：若 handler 把它排在 GetByID 之前，本用例会看到 500。
		replayerErr: errors.New("systemconfig: 读库失败"),
		// 故意不注入任何流水：id=999 必然查不到。
	})

	e := decode(t, doAuthed(r, http.MethodPost,
		"/api/admin/v1/platform/callback-events/999/replay", ""))
	if e.Code != http.StatusNotFound {
		t.Fatalf("code = %d, want 404（不是取管线失败的 500）", e.Code)
	}
}

func TestReleaseCheckReplayPreservesResult(t *testing.T) {
	event := &callback.Event{ID: 4001, RawEncrypted: "encrypted", ProcessStatus: callback.StatusSucceeded}
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true, callbackEvents: []*callback.Event{event}, replayErr: callback.ErrReleaseCheckReplay})
	e := decode(t, doAuthed(r, http.MethodPost, "/api/admin/v1/platform/callback-events/4001/replay", ""))
	if e.Message != callback.ErrReleaseCheckReplay.Error() || event.ProcessStatus != callback.StatusSucceeded || event.ProcessError != "" {
		t.Errorf("响应 %q, status=%d detail=%q", e.Message, event.ProcessStatus, event.ProcessError)
	}
}
