package oaclient

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/accesskey"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
)

type profile struct{}

func (profile) GetProfile(context.Context, string) (*authorizer.Profile, error) {
	return &authorizer.Profile{UserName: "gh"}, nil
}
func (profile) OABinding(context.Context, int64, string) (string, error) { return "123", nil }

type forward struct{ calls int }

func (f *forward) HandleWithReply(context.Context, *callback.Message, callback.Delivery) ([]byte, error) {
	f.calls++
	return []byte("forward"), nil
}
func TestReplyDispatch(t *testing.T) {
	secret := strings.Repeat("a", 32)
	r := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		sig, err := accesskey.Parse(req.Header, time.Now())
		if err != nil || !sig.Verify(req, body, secret) || req.URL.Path != "/internal/oa/reply" {
			t.Error("signature")
		}
		var in struct {
			TenantID int64
			Binding  string
			Message  callback.Message
		}
		if json.Unmarshal(body, &in) != nil || in.TenantID != 1 || in.Binding != "123" {
			t.Error("wrong account")
		}
		if in.Message.Content == "fail" {
			w.WriteHeader(503)
			return
		}
		var data []byte
		if in.Message.Content == "match" {
			data = []byte("reply")
		}
		_ = json.NewEncoder(w).Encode(struct{ Reply []byte }{data})
	}))
	defer r.Close()
	client, err := New(r.URL, "ak_test", secret)
	if err != nil {
		t.Fatal(err)
	}
	f := &forward{}
	d := Delivery{client, profile{}, f}
	id := int64(1)
	for _, tc := range []struct {
		content, to string
		attempt     callback.Attempt
		want        string
		fail        bool
	}{
		{"match", "gh", callback.AttemptInitial, "reply", false},
		{"miss", "gh", callback.AttemptInitial, "forward", false},
		{"match", "wrong", callback.AttemptInitial, "forward", false},
		{"match", "gh", callback.AttemptReplay, "forward", false},
		{"fail", "gh", callback.AttemptInitial, "", true},
	} {
		data, err := d.HandleWithReply(t.Context(), &callback.Message{AuthorizerAppid: "wx_a", MsgType: "text", FromUserName: "from", ToUserName: tc.to, Content: tc.content}, callback.Delivery{TenantID: &id, Attempt: tc.attempt})
		if string(data) != tc.want || (err != nil) != tc.fail {
			t.Errorf("case %+v: %s %v", tc, data, err)
		}
	}
	if f.calls != 3 {
		t.Fatalf("forwarded %d", f.calls)
	}
}

func TestNonReplyEventsAlwaysReachDownstream(t *testing.T) {
	f := &forward{}
	d := Delivery{Next: f}
	tid := int64(1)
	for _, event := range []string{"unsubscribe", "VIEW", callback.EventPublishJobFinish} {
		msg := &callback.Message{MsgType: "event", Event: event, FromUserName: "from", ToUserName: "to"}
		reply, err := d.HandleWithReply(t.Context(), msg, callback.Delivery{TenantID: &tid})
		if err != nil || string(reply) != "forward" {
			t.Fatal(event, err)
		}
	}
	if f.calls != 3 {
		t.Fatal(f.calls)
	}
}
