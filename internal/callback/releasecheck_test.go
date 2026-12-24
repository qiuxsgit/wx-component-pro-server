package callback_test

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxcrypto"
)

var releaseAccounts = []struct {
	app, user string
	official  bool
}{
	{"wx570bc396a51b8ff8", "gh_3c884a361561", true},
	{"wx9252c5e0bb1836fc", "gh_c0f28a78b318", true},
	{"wx8e1097c5bc82cde9", "gh_3f222ed8d140", true},
	{"wx14550af28c71a144", "gh_26128078e9ab", true},
	{"wxa35b9c23cfe664eb", "gh_2b3713f184a6", true},
	{"wxd101a85aa106f53e", "gh_8dad206e9538", false},
	{"wxc39235c15087f6f3", "gh_905ae9d01059", false},
	{"wx7720d01d4b2a4500", "gh_393666f1fdf4", false},
	{"wx05d483572dcd5d8b", "gh_39abb5d4e1b7", false},
	{"wx5910277cae6fd970", "gh_7818dcb60240", false},
}

func releaseText(t *testing.T, c *wxcrypto.Crypto, app, user, content string) callback.Incoming {
	in := authorizerIncoming(t, c, testAppID, strings.NewReplacer("gh_abc", user, "你好", content).Replace(textMsgXML))
	in.AuthorizerAppID = app
	return in
}

func TestReleaseCheckPassive(t *testing.T) {
	for _, a := range releaseAccounts {
		t.Run(a.app, func(t *testing.T) {
			repo := &recordingRepo{}
			p, c := newPipeline(t, repo)
			fb := &replyingFallback{}
			p.SetAuthorizerFallback(fb)
			in := releaseText(t, c, a.app, a.user, "TESTCOMPONENT_MSG_TYPE_TEXT")
			res, err := p.Process(t.Context(), in)
			if err != nil || res.Retriable || fb.calls != 0 || len(repo.events) != 1 {
				t.Fatalf("err=%v forwarded=%d", err, fb.calls)
			}
			if !a.official {
				if len(res.Reply) != 0 || repo.markedStatus != callback.StatusSkipped {
					t.Fatal("小程序不应被动回复")
				}
				return
			}
			var env struct{ Encrypt, MsgSignature, TimeStamp, Nonce string }
			if xml.Unmarshal(res.Reply, &env) != nil || !wxcrypto.VerifySignature(testToken, env.TimeStamp, env.Nonce, env.Encrypt, env.MsgSignature) {
				t.Fatal("回包验签失败")
			}
			body, id, err := c.Decrypt(env.Encrypt)
			var msg callback.Message
			if err != nil || id != testAppID || xml.Unmarshal(body, &msg) != nil || msg.ToUserName != "oUser001" || msg.FromUserName != a.user ||
				msg.MsgType != "text" || msg.Content != "TESTCOMPONENT_MSG_TYPE_TEXT_callback" || msg.CreateTime == 0 || repo.markedStatus != callback.StatusSucceeded {
				t.Fatalf("回复错误: %s, %v", body, err)
			}
		})
	}
}

func TestReleaseCheckIsolation(t *testing.T) {
	a := releaseAccounts[0]
	for _, typ := range []string{"authorized", "updateauthorized", "unauthorized"} {
		repo := &recordingRepo{}
		p, c := newPipeline(t, repo)
		h := &countingHandler{}
		p.Register(typ, h)
		in := buildIncoming(t, c, testAppID, fmt.Sprintf("<xml><InfoType>%s</InfoType><AuthorizerAppid>%s</AuthorizerAppid><AuthorizationCode>one-use</AuthorizationCode></xml>", typ, a.app))
		res, err := p.Process(t.Context(), in)
		if err != nil || res.Retriable || len(res.Reply) > 0 || len(repo.events) != 1 || h.calls != 0 || repo.markedStatus != callback.StatusSkipped {
			t.Errorf("%s 进入正式授权流程: calls=%d err=%v", typ, h.calls, err)
		}
		if err := p.ReplayEvent(t.Context(), repo.events[0], nil); !errors.Is(err, callback.ErrReleaseCheckReplay) || h.calls != 0 {
			t.Error("重放不应触发正式授权")
		}
	}
	for _, tc := range []struct {
		app, user, content string
		forwards           int
	}{
		{a.app, "gh_wrong", "QUERY_AUTH_CODE:abc", 0},
		{a.app, a.user, "QUERY_AUTH_CODE:  ", 0},
		{a.app, a.user, "other", 0},
		{"real", a.user, "QUERY_AUTH_CODE:abc", 0},
		{"real", "gh_real", "QUERY_AUTH_CODE:abc", 1},
		{"real", "gh_real", "TESTCOMPONENT_MSG_TYPE_TEXT", 1},
	} {
		repo := &recordingRepo{}
		p, c := newPipeline(t, repo)
		fb := &replyingFallback{}
		p.SetAuthorizerFallback(fb)
		res, err := p.Process(t.Context(), releaseText(t, c, tc.app, tc.user, tc.content))
		if tc.forwards == 0 && !errors.Is(p.ReplayEvent(t.Context(), repo.events[0], nil), callback.ErrReleaseCheckReplay) {
			t.Error("测试号消息重放未拦截")
		}
		if err != nil || len(res.Reply) != 0 || fb.calls != tc.forwards || tc.forwards == 0 && repo.markedStatus != callback.StatusSkipped {
			t.Errorf("%+v: forwarded=%d err=%v", tc, fb.calls, err)
		}
	}
}

type releaseRepo struct {
	recordingRepo
	done chan int8
}

func (r *releaseRepo) MarkProcessed(_ context.Context, _ int64, status int8, _ string) error {
	r.done <- status
	return nil
}

func TestReleaseCheckCustomerReply(t *testing.T) {
	for _, a := range releaseAccounts {
		t.Run(a.app, func(t *testing.T) {
			repo := &releaseRepo{done: make(chan int8, 2)}
			_, c := newPipeline(t, repo)
			var calls atomic.Int32
			wait, unblock := context.WithCancel(t.Context())
			defer unblock()
			send := func(ctx context.Context, app, fan, code string) error {
				calls.Add(1)
				select {
				case <-wait.Done():
				case <-time.After(2 * time.Second):
					t.Error("HTTP 回调阻塞在客服调用上")
				}
				if _, ok := ctx.Deadline(); !ok || ctx.Err() != nil || app != a.app || fan != "oUser001" || code != "a:b" {
					t.Error("检测参数或上下文错误")
				}
				if a == releaseAccounts[0] {
					return errors.New("发送失败")
				}
				return nil
			}
			p := callback.NewPipeline(callback.PipelineDeps{Crypto: c, Repo: repo, MC: cache.NewLocal(), Logger: slog.Default(), ReplyReleaseCheck: send})
			fb := &replyingFallback{}
			p.SetAuthorizerFallback(fb)
			r := gin.New()
			r.POST("/wx/isv/app/:appid/callback", callback.NewGinHandler(func() *callback.Pipeline { return p }, callback.SourceAuthorizer, slog.Default()))
			in := releaseText(t, c, a.app, a.user, "QUERY_AUTH_CODE:a:b")
			q := url.Values{"msg_signature": {in.Signature}, "timestamp": {in.Timestamp}, "nonce": {in.Nonce}}
			path := "/wx/isv/app/" + a.app + "/callback?" + q.Encode()
			want := "success"
			if a.official {
				want = ""
			}
			for range 2 {
				rec := doCallback(t, r, path, in.Body)
				if rec.Code != 200 || rec.Body.String() != want || fb.calls != 0 {
					t.Fatalf("响应 %d %q, forwarded=%d", rec.Code, rec.Body.String(), fb.calls)
				}
			}
			unblock()
			wantStatus := callback.StatusSucceeded
			if a == releaseAccounts[0] {
				wantStatus = callback.StatusFailed
			}
			select {
			case status := <-repo.done:
				if status != wantStatus {
					t.Fatalf("status=%d want %d", status, wantStatus)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("流水未更新")
			}
			if len(repo.events) != 1 || p.ReplayEvent(t.Context(), repo.events[0], nil) == nil || calls.Load() != 1 || fb.calls != 0 {
				t.Error("重复发送或转发")
			}
		})
	}
}
