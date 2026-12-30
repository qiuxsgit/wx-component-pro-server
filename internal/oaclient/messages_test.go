package oaclient

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/accesskey"
)

func TestSignedOAMessages(t *testing.T) {
	secret := strings.Repeat("z", 32)
	for _, tc := range []struct {
		reply string
		want  int
	}{
		{"disconnect", 50203}, {"redirect", 50203}, {`{"code":200,"data":{}}`, 50203}, {`{"code":200,"data":{"accepted":true}}garbage`, 50203},
		{`{"code":403,"subCode":40301,"message":"private"}`, 40301}, {`{"code":400,"subCode":40005,"message":"private"}`, 40005},
		{`{"code":502,"subCode":50203,"message":"private"}`, 50203},
		{`{"code":200,"data":{"accepted":true,"msgid":"999999999999999999"}}`, 0},
	} {
		wechatCalls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			wechatCalls++
			body, _ := io.ReadAll(r.Body)
			sig, err := accesskey.Parse(r.Header, time.Now())
			if err != nil || !sig.Verify(r, body, secret) || r.Method != "POST" || r.URL.RequestURI() != "/internal/oa/messages" {
				t.Error("invalid signature")
			}
			var req map[string]any
			if json.Unmarshal(body, &req) != nil || req["actor_id"] != "2" || req["source"] != "access_key" || req["binding"] != "3" || req["tenant_id"] != "1" || req["action"] != "send" || req["target_ownership"] != "4" {
				t.Error("wire")
			}
			switch tc.reply {
			case "disconnect":
				panic(http.ErrAbortHandler)
			case "redirect":
				http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
				return
			}
			w.Header().Set("X-Wechat-Errcode", "43101")
			_, _ = io.WriteString(w, tc.reply)
		}))
		c, err := New(srv.URL, "ak_test", secret)
		if err != nil {
			t.Fatal(err)
		}
		res, err := c.Messages(t.Context(), MessageRequest{TenantID: 1, ActorID: 2, Binding: "3", AppID: "wxA", Source: "access_key", Action: "send", Kind: "oa_template", TargetOwnership: "4", Payload: json.RawMessage(`{"template_id":"ab"}`)})
		srv.Close()
		if tc.want == 0 {
			if err != nil || !strings.Contains(string(res.Data), `"msgid":"999999999999999999"`) {
				t.Fatal(err, string(res.Data))
			}
			continue
		}
		if err == nil {
			t.Fatal(tc)
		}
		subCode, hint := MessageFailure(err)
		if tc.want == 50203 && (subCode != 50203 || wechatCalls != 1) {
			t.Fatal("结果未知时不得重发")
		}
		if subCode != tc.want || strings.Contains(hint+err.Error(), "private") || (tc.want == 40005 && (res.ErrCode != 43101 || !strings.Contains(hint, "43101"))) {
			t.Fatal(tc, err, hint)
		}
	}
}
