package mpdev_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func validSend() mpdev.SubscribeMessage {
	return mpdev.SubscribeMessage{ToUser: "one", TemplateID: "private", Data: map[string]mpdev.MessageValue{"thing1": {Value: "茶"}}}
}

func TestSubscribeInvalid(t *testing.T) {
	svc := mpdev.NewService(mpdev.Deps{})
	ctx := t.Context()
	for _, in := range []mpdev.AddSubscribeInput{{"99", []int{1}, "茶"}, {"99", []int{1, 1}, "茶"}, {"99", []int{1, 2, 3, 4, 5, 6}, "茶"}, {"99", []int{1, 2}, " "}, {"99", []int{1, 2}, strings.Repeat("茶", 16)}} {
		if _, err := svc.AddSubscribeTemplate(ctx, "wx", in, func() error { return nil }); !errors.Is(err, mpdev.ErrSubscribeInput) {
			t.Fatal(in, err)
		}
	}
	for _, page := range []string{"https://host", "//host", "../host", "index\\host", "?x=1", "javascript:alert(1)"} {
		msg := validSend()
		msg.Page = page
		if _, err := svc.SendSubscribeMessage(ctx, "wx", msg, func() error { return nil }); !errors.Is(err, mpdev.ErrSubscribeInput) {
			t.Fatal(page, err)
		}
	}
	for _, edit := range []func(*mpdev.SubscribeMessage){
		func(m *mpdev.SubscribeMessage) { m.ToUser = "a,b" },
		func(m *mpdev.SubscribeMessage) { m.Lang = "cn" },
		func(m *mpdev.SubscribeMessage) { m.MiniprogramState = "dev" },
		func(m *mpdev.SubscribeMessage) { m.Data = nil },
		func(m *mpdev.SubscribeMessage) { m.Data["bad.name"] = mpdev.MessageValue{Value: "x"} },
		func(m *mpdev.SubscribeMessage) { m.Data["thing1"] = mpdev.MessageValue{Value: " "} },
	} {
		msg := validSend()
		edit(&msg)
		if _, err := svc.SendSubscribeMessage(ctx, "wx", msg, func() error { return nil }); !errors.Is(err, mpdev.ErrSubscribeInput) {
			t.Fatal(err)
		}
	}
	for _, pair := range [][2]int{{-1, 20}, {1, 0}, {0, 31}} {
		if _, err := svc.PublicTemplates(ctx, "wx", 1, pair[0], pair[1]); !errors.Is(err, mpdev.ErrSubscribeInput) {
			t.Fatal(pair, err)
		}
	}
	for _, p := range []authorizer.Profile{{AccountType: 1, AuthStatus: 1, FuncIDs: []int{18}}, {AccountType: 2, AuthStatus: 0, FuncIDs: []int{18}}, {AccountType: 2, AuthStatus: 1}} {
		svc = mpdev.NewService(mpdev.Deps{Profiles: &profileStore{p}})
		if _, err := svc.SubscribeTemplates(ctx, "wx"); err == nil {
			t.Fatal("unauthorized")
		}
	}
}

func TestSubscribeRetry(t *testing.T) {
	for _, stop := range []string{"success", "expired", "permission"} {
		t.Run(stop, func(t *testing.T) {
			calls, checks, invalid := 0, 0, 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				body, _ := io.ReadAll(r.Body)
				if !strings.Contains(string(body), `"miniprogram_state":"formal","lang":"zh_CN"`) {
					t.Error(string(body))
				}
				if calls == 1 || stop == "expired" {
					_, _ = fmt.Fprint(w, `{"errcode":42001,"errmsg":"secret"}`)
					return
				}
				_, _ = fmt.Fprint(w, `{"errcode":0}`)
			}))
			defer server.Close()
			p := &profileStore{authorizer.Profile{AccountType: 2, AuthStatus: 1, FuncIDs: []int{18}}}
			svc := mpdev.NewService(mpdev.Deps{Profiles: p, AuthToken: fakeAuthToken{value: "token"}, Subscribe: wxopen.NewClient(wxopen.WithBaseURL(server.URL)), InvalidateToken: func(context.Context, string) error { invalid++; return nil }})
			res, err := svc.SendSubscribeMessage(t.Context(), "wx", validSend(), func() error {
				checks++
				if checks == 2 && stop == "permission" {
					return errors.New("denied")
				}
				return nil
			})
			want := 2
			if stop == "permission" {
				want = 1
			}
			if calls != want || checks != 2 || invalid != 1 || res.Accepted != (stop == "success") || (err == nil) != res.Accepted || strings.Contains(fmt.Sprint(err), "secret") {
				t.Fatal(calls, checks, invalid, res, err)
			}
		})
	}
}
