package wxopen_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type fakeTokenProvider struct {
	tokens      []string
	idx         int32
	invalidated int32
}

func (f *fakeTokenProvider) ComponentToken(context.Context) (string, error) {
	i := atomic.LoadInt32(&f.idx)
	if int(i) >= len(f.tokens) {
		return f.tokens[len(f.tokens)-1], nil
	}
	return f.tokens[i], nil
}

func (f *fakeTokenProvider) InvalidateComponentToken(context.Context) error {
	atomic.AddInt32(&f.invalidated, 1)
	atomic.AddInt32(&f.idx, 1)
	return nil
}

// 40001 必须触发「作废缓存 → 重取 → 重试一次」，且只重试一次。
func TestPostWithTokenSelfHealsOnce(t *testing.T) {
	var calls int32
	var seenTokens []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		seenTokens = append(seenTokens, r.URL.Query().Get("access_token"))
		if n == 1 {
			_, _ = w.Write([]byte(`{"errcode":40001,"errmsg":"invalid credential"}`))
			return
		}
		_, _ = w.Write([]byte(`{"errcode":0,"ok":true}`))
	}))
	defer srv.Close()

	tp := &fakeTokenProvider{tokens: []string{"stale", "fresh"}}
	api := wxopen.NewComponentAPI(wxopen.NewClient(wxopen.WithBaseURL(srv.URL)), tp)

	var out struct {
		OK bool `json:"ok"`
	}
	if err := api.PostWithToken(context.Background(), "/wxa/anything", nil, &out); err != nil {
		t.Fatalf("PostWithToken() error = %v", err)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("上游被调用 %d 次, want 2（首次失败 + 重试一次）", got)
	}
	if got := atomic.LoadInt32(&tp.invalidated); got != 1 {
		t.Fatalf("Invalidate 调用 %d 次, want 1", got)
	}
	if len(seenTokens) != 2 || seenTokens[0] != "stale" || seenTokens[1] != "fresh" {
		t.Fatalf("送出的 token 序列 = %v, want [stale fresh]", seenTokens)
	}
}

// 持续 40001 不得无限重试——只重试一次就放弃。
func TestPostWithTokenRetriesOnlyOnce(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&calls, 1)
		_, _ = w.Write([]byte(`{"errcode":40001,"errmsg":"invalid credential"}`))
	}))
	defer srv.Close()

	tp := &fakeTokenProvider{tokens: []string{"a", "b", "c"}}
	api := wxopen.NewComponentAPI(wxopen.NewClient(wxopen.WithBaseURL(srv.URL)), tp)

	var out struct{}
	if err := api.PostWithToken(context.Background(), "/wxa/anything", nil, &out); err == nil {
		t.Fatal("PostWithToken() error = nil, want 持续 40001 应最终失败")
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("上游被调用 %d 次, want 2（不得无限重试）", got)
	}
}

// 非 token 类错误不得触发自愈重试。
func TestPostWithTokenDoesNotRetryOtherErrors(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&calls, 1)
		_, _ = w.Write([]byte(`{"errcode":40013,"errmsg":"invalid appid"}`))
	}))
	defer srv.Close()

	tp := &fakeTokenProvider{tokens: []string{"a"}}
	api := wxopen.NewComponentAPI(wxopen.NewClient(wxopen.WithBaseURL(srv.URL)), tp)

	var out struct{}
	if err := api.PostWithToken(context.Background(), "/x", nil, &out); err == nil {
		t.Fatal("error = nil, want 40013 冒泡")
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("上游被调用 %d 次, want 1（非 token 错误不得重试）", got)
	}
	if got := atomic.LoadInt32(&tp.invalidated); got != 0 {
		t.Fatalf("Invalidate 调用 %d 次, want 0", got)
	}
}
