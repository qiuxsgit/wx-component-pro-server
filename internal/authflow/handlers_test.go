package authflow_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authflow"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// authorized 事件带的 AuthorizationCode 就是 auth_code，处理方式与 /inner/auth-callback 一致。
func TestAuthorizedHandlerCompletesAuthorization(t *testing.T) {
	wx := &fakeWx{
		authResult: &wxopen.AuthResult{AuthorizerAppID: "wxauth", RefreshToken: "rtok", FuncIDs: []int{1}},
		info:       &wxopen.AuthorizerInfo{NickName: "n"},
	}
	store := &recordingStore{}
	h := authflow.NewAuthorizedHandler(newService(wx, store), discard())

	err := h.Handle(context.Background(), &callback.Message{
		InfoType:          callback.InfoTypeAuthorized,
		AuthorizerAppid:   "wxauth",
		AuthorizationCode: "authcode",
	})
	if err != nil {
		t.Fatalf("Handle() error = %v", err)
	}
	if wx.gotAuthCode != "authcode" {
		t.Fatalf("未把事件里的 AuthorizationCode 送去换授权, got %q", wx.gotAuthCode)
	}
	if len(store.order) == 0 || store.order[0] != "refresh" {
		t.Fatalf("落库顺序 = %v, want refresh 在最前", store.order)
	}
}

// 缺 AuthorizationCode 必须报错——没有它就换不到 refresh_token，静默跳过等于丢授权。
func TestAuthorizedHandlerRejectsMissingCode(t *testing.T) {
	store := &recordingStore{}
	h := authflow.NewAuthorizedHandler(newService(&fakeWx{}, store), discard())

	err := h.Handle(context.Background(), &callback.Message{
		InfoType:        callback.InfoTypeAuthorized,
		AuthorizerAppid: "wxauth",
	})
	if err == nil {
		t.Fatal("error = nil，缺 AuthorizationCode 必须报错")
	}
	if len(store.order) != 0 {
		t.Fatalf("不应有写入, order = %v", store.order)
	}
}

type statusStore struct {
	recordingStore
	gotAppID  string
	gotStatus int8
	gotAt     time.Time
}

func (s *statusStore) SetAuthStatus(_ context.Context, appID string, status int8, at time.Time) error {
	s.order = append(s.order, "status")
	s.gotAppID, s.gotStatus, s.gotAt = appID, status, at
	return nil
}

// unauthorized 事件要置状态失效并记录取消时间，时间取事件的 CreateTime 而非本地当前时间。
func TestUnauthorizedHandlerSetsStatusWithEventTime(t *testing.T) {
	store := &statusStore{}
	h := authflow.NewUnauthorizedHandler(store, discard())

	const createTime = int64(1700000000)
	err := h.Handle(context.Background(), &callback.Message{
		InfoType:        callback.InfoTypeUnauthorized,
		AuthorizerAppid: "wxauth",
		CreateTime:      createTime,
	})
	if err != nil {
		t.Fatalf("Handle() error = %v", err)
	}
	if store.gotAppID != "wxauth" {
		t.Fatalf("appID = %q", store.gotAppID)
	}
	if store.gotStatus != authorizer.AuthStatusUnauthorized {
		t.Fatalf("status = %d, want %d", store.gotStatus, authorizer.AuthStatusUnauthorized)
	}
	// 用事件时间而非本地时间：重放历史事件时时间才是对的。
	if store.gotAt.Unix() != createTime {
		t.Fatalf("取消时间 = %v, want 事件的 CreateTime %d", store.gotAt, createTime)
	}
}

func TestUnauthorizedHandlerRejectsMissingAppID(t *testing.T) {
	store := &statusStore{}
	h := authflow.NewUnauthorizedHandler(store, discard())

	if err := h.Handle(context.Background(), &callback.Message{
		InfoType: callback.InfoTypeUnauthorized,
	}); err == nil {
		t.Fatal("error = nil，缺 AuthorizerAppid 必须报错")
	}
}
