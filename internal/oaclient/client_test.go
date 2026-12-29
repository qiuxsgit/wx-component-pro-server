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
func TestAnalyticsRejectSafeCode(t *testing.T) {
	r := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("X-Analytics-Stage", "account")
		http.Error(w, "private", http.StatusServiceUnavailable)
	}))
	defer r.Close()
	c, setupErr := New(r.URL, "ak_test", strings.Repeat("s", 32))
	if setupErr != nil {
		t.Fatal(setupErr)
	}
	err := c.Analytics(t.Context(), struct{}{}, &struct{}{})
	if err == nil || !strings.Contains(err.Error(), "503") || !strings.Contains(err.Error(), "账号") || strings.Contains(err.Error(), "private") {
		t.Fatalf("%v", err)
	}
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

func TestFanDispatch(t *testing.T) {
	for _, tc := range []struct {
		event        string
		attempt      callback.Attempt
		reply, calls string
	}{
		{"subscribe", callback.AttemptInitial, "welcome", "/fans/reply"},
		{"unsubscribe", callback.AttemptInitial, "forward", "/fans"},
		{"subscribe", callback.AttemptReplay, "forward", ""},
		{"unsubscribe", callback.AttemptReplay, "forward", ""},
	} {
		t.Run(tc.event+string(tc.attempt), func(t *testing.T) {
			secret := strings.Repeat("a", 32)
			var calls strings.Builder
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				data, _ := io.ReadAll(r.Body)
				sig, err := accesskey.Parse(r.Header, time.Now())
				var in struct {
					TenantID int64
					Binding  string
					Message  callback.Message
				}
				if err != nil || !sig.Verify(r, data, secret) || json.Unmarshal(data, &in) != nil || in.TenantID != 1 || in.Binding != "123" || in.Message.Event != tc.event || in.Message.FromUserName != "from" {
					t.Error("bad event")
				}
				calls.WriteString(strings.TrimPrefix(r.URL.Path, "/internal/oa"))
				_ = json.NewEncoder(w).Encode(struct{ Reply []byte }{[]byte("welcome")})
			}))
			defer server.Close()
			client, err := New(server.URL, "ak_test", secret)
			if err != nil {
				t.Fatal(err)
			}
			d := Delivery{client, profile{}, &forward{}}
			tid := int64(1)
			data, err := d.HandleWithReply(t.Context(), &callback.Message{AuthorizerAppid: "wx_a", MsgType: "event", Event: tc.event, FromUserName: "from", ToUserName: "gh"}, callback.Delivery{TenantID: &tid, Attempt: tc.attempt})
			if err != nil || string(data) != tc.reply || calls.String() != tc.calls {
				t.Errorf("%q %v calls %q", data, err, calls.String())
			}
		})
	}
}

func TestMassResultDelivery(t *testing.T) {
	secret := strings.Repeat("b", 32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sig, err := accesskey.Parse(r.Header, time.Now())
		var in callback.Message
		if err != nil || !sig.Verify(r, body, secret) || r.URL.Path != "/internal/oa/publish" || json.Unmarshal(body, &in) != nil || in.AuthorizerAppid != "wx_a" || in.Event != "MASSSENDJOBFINISH" || string(in.Raw) != "<xml/>" {
			t.Error("missing signed mass result")
		}
		_, _ = io.WriteString(w, "{}")
	}))
	defer server.Close()
	client, err := New(server.URL, "ak_test", secret)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Handle(t.Context(), &callback.Message{AuthorizerAppid: "wx_a", Event: "MASSSENDJOBFINISH", Raw: []byte("<xml/>")}); err != nil {
		t.Fatal(err)
	}
}

func TestUnionID(t *testing.T) {
	secret := strings.Repeat("b", 32)
	for _, reply := range []string{`{"status":"found","unionid":"u1"}`, `{"status":"unsupported"}`, `{"status":"found"}`, `{"status":"missing","unionid":"u1"}`, `{"status":"missing"}{}`, "failure"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			sig, err := accesskey.Parse(r.Header, time.Now())
			if err != nil || !sig.Verify(r, body, secret) || r.URL.Path != "/internal/oa/unionid" || r.Method != "POST" || string(body) != `{"tenant_id":"17","appid":"wxA","ownership_binding":"11","binding_id":"2","open_appid":"wxOpen","openid":"oA"}` {
				t.Error("invalid signed request")
			}
			if reply == "failure" {
				w.WriteHeader(503)
			}
			_, _ = io.WriteString(w, reply)
		}))
		c, err := New(srv.URL, "ak_test", secret)
		if err != nil {
			t.Fatal(err)
		}
		out, err := c.UnionID(t.Context(), UnionIDRequest{"17", "wxA", "11", "2", "wxOpen", "oA"})
		srv.Close()
		if reply == `{"status":"found","unionid":"u1"}` {
			if err != nil || out.UnionID != "u1" {
				t.Fatal(out, err)
			}
		} else if err == nil {
			t.Fatal(reply)
		}
	}
}
