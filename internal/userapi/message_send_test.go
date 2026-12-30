package userapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-common/accesskey"
	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaclient"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
	"github.com/gin-gonic/gin"
)

type sendProbe struct {
	*oaTestStores
	bindingErr error
	AccessKeyStore
	LogStore
	enc                 string
	off, revoked, moved bool
	denyTarget          bool
	audits              []oplog.Record
	logs                bytes.Buffer
	r                   *gin.Engine
	calls               atomic.Int32
	invalidations       int
}

func (p *sendProbe) OABinding(ctx context.Context, tid int64, app string) (string, error) {
	if p.bindingErr != nil {
		return "", p.bindingErr
	}
	return p.oaTestStores.OABinding(ctx, tid, app)
}

func (p *sendProbe) Append(_ context.Context, r oplog.Record) error {
	p.audits = append(p.audits, r)
	return nil
}

func (p *sendProbe) CheckMessageKey(_ context.Context, key, app, kind string) (int64, int64, string, error) {
	if p.off || key != "ak_test" || kind == "mp_subscribe" && app != "wxM" || kind != "mp_subscribe" && app != "wxA" {
		return 0, 0, "", tenant.ErrForbidden
	}
	return 8, 1, p.enc, nil
}

func (p *sendProbe) KeyMessageTarget(_ context.Context, tid, key int64, app string) (tenant.MessageTarget, error) {
	if tid != 1 || key != 8 || app != "wxM" {
		return tenant.MessageTarget{}, tenant.ErrForbidden
	}
	return tenant.MessageTarget{AppID: app, Ownership: "123"}, nil
}

func (p *sendProbe) CheckMessageKeyID(_ context.Context, tid, key int64, app, kind string) error {
	if p.revoked || tid != 1 || key != 8 || kind == "mp_subscribe" && app != "wxM" || kind != "mp_subscribe" && app != "wxA" {
		return tenant.ErrForbidden
	}
	return nil
}

func (p *sendProbe) CheckKeyAction(_ context.Context, tid, key int64, app string, action tenant.KeyAction) error {
	if p.denyTarget || tid != 1 || key != 8 || app != "wxM" || action != tenant.KeyMessageTarget {
		return tenant.ErrForbidden
	}
	return nil
}

func (p *sendProbe) CheckKeyMessageTarget(_ context.Context, tid, key int64, app, v string) error {
	if p.moved || tid != 1 || key != 8 || app != "wxM" || v != "123" {
		return tenant.ErrForbidden
	}
	return nil
}

func (p *sendProbe) Token(context.Context, string) (string, error) { return "token-private", nil }

const sendPath = "/api/v1/integration/messages/send"
const mpBody = `{"appid":"wxM", "kind":"mp_subscribe","touser":"veryPrivateID","template_id":"tpl","page":"path?hiddenParam","data":{"thing1":{"value":"veryPrivateText"}}}`
const oaBody = `{"appid":"wxA","kind":"oa_template","touser":"veryPrivateID","template_id":"tpl","miniprogram":{"appid":"wxM","pagepath":"pages/a"},"data":{"thing1":{"value":"veryPrivateText"}}}`

func newSendProbe(t *testing.T, reply string) *sendProbe {
	t.Helper()
	box, _ := secretbox.New(strings.Repeat("ab", 32))
	enc, _ := box.Seal("test-secret")
	p := &sendProbe{enc: enc, r: gin.New()}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := p.calls.Add(1)
		if r.URL.Path == "/internal/oa/messages" {
			var in oaclient.MessageRequest
			if json.NewDecoder(r.Body).Decode(&in) != nil || in.TenantID != 1 || in.ActorID != 8 || in.Source != "access_key" || strings.Contains(string(in.Payload), "miniprogram") != (in.TargetOwnership == "123") || in.Binding != "42" || in.AppID != "wxA" || in.Action != "send" || strings.Contains(string(in.Payload), "kind") {
				t.Error("invalid OA request")
			}
			if reply != "retry" {
				w.Header().Set("X-Wechat-Errcode", "43101")
				_, _ = io.WriteString(w, reply)
				return
			}
			_, _ = io.WriteString(w, `{"code":200,"data":{"accepted":true,"msgid":"9007199254740993"}}`)
			return
		}
		if r.URL.Path != "/cgi-bin/message/subscribe/send" {
			t.Error(r.URL.Path)
		}
		if reply == "retry" {
			if n == 1 {
				_, _ = io.WriteString(w, `{"errcode":40001}`)
			} else {
				_, _ = io.WriteString(w, `{"errcode":0}`)
			}
			return
		}
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	client, _ := oaclient.New(srv.URL, "ak_test", strings.Repeat("a", 32))
	p.oaTestStores = &oaTestStores{row: authorizer.Profile{AppID: "wxA", AccountType: 1}, binding: "42"}
	mini := mpdev.NewService(mpdev.Deps{
		Profiles:  &oaTestStores{row: authorizer.Profile{AppID: "wxM", AccountType: 2, AuthStatus: 1, FuncIDs: []int{18}}},
		AuthToken: p, Subscribe: wxopen.NewClient(wxopen.WithBaseURL(srv.URL)),
		InvalidateToken: func(context.Context, string) error { p.invalidations++; return nil },
	})
	a := New(Deps{
		KeyBox: box, Cache: cache.NewLocal(), AccessKeys: p, Oplog: p,
		Logger: slog.New(slog.NewTextHandler(&p.logs, nil)), OA: OAIntegration{Profiles: p}, OAMessages: client,
		MPDev: func(context.Context) (*mpdev.Service, error) { return mini, nil },
	})
	a.Register(p.r.Group("/api/v1"))
	return p
}

func signedSend(t *testing.T, body string) *http.Request {
	t.Helper()
	r := httptest.NewRequest("POST", sendPath, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if err := accesskey.NewSigner("ak_test", "test-secret").Sign(r, []byte(body)); err != nil {
		t.Fatal(err)
	}
	return r
}

func (p *sendProbe) run(t *testing.T, r *http.Request, want int) string {
	t.Helper()
	w := httptest.NewRecorder()
	p.r.ServeHTTP(w, r)
	var res struct{ Code int }
	if json.Unmarshal(w.Body.Bytes(), &res) != nil || res.Code != want {
		t.Fatalf("want %d, got %s", want, w.Body.String())
	}
	return w.Body.String()
}

func TestSendMessageContract(t *testing.T) {
	p := newSendProbe(t, "retry")
	for _, extra := range []string{`"kind":"mp_subscribe"`, `"url":""`, `"unknown":0`, `"Appid":"wxM"`, `"miniprogram":null`, `"appid":"wxM"`} {
		p.run(t, signedSend(t, mpBody[:len(mpBody)-1]+","+extra+"}"), 400)
	}
	for _, bad := range []string{mpBody + "{}", strings.Replace(mpBody, `"value":`, `"value":"first","value":`, 1), strings.Replace(mpBody, "mp_subscribe", "other", 1), strings.Replace(oaBody, `"miniprogram"`, `"lang":"zh_CN","miniprogram"`, 1)} {
		p.run(t, signedSend(t, bad), 400)
	}
	req := signedSend(t, mpBody)
	req.Header.Set("Content-Type", "text/plain")
	p.run(t, req, 400)
	req = signedSend(t, mpBody)
	req.URL.RawQuery = "x=1"
	p.run(t, req, 400)
	req = signedSend(t, mpBody)
	req.Body = io.NopCloser(strings.NewReader(mpBody + " "))
	p.run(t, req, 401)
	req = signedSend(t, mpBody)
	req.Header.Set("X-Timestamp", "1700000000")
	p.run(t, req, 401)
	p.off = true
	p.run(t, signedSend(t, mpBody), 403)
	p.off = false
	p.run(t, signedSend(t, strings.Replace(mpBody, "wxM", "wxA", 1)), 403)
	p.run(t, signedSend(t, strings.Replace(oaBody, "wxM", "wxZ", 1)), 403)
	p.revoked = true
	p.run(t, signedSend(t, mpBody), 403)
	p.revoked = false
	p.moved = true
	p.run(t, signedSend(t, mpBody), 403)
	p.moved = false
	if p.calls.Load() != 0 {
		t.Fatal("unauthorized send")
	}
	req = signedSend(t, mpBody)
	replay := signedSend(t, mpBody)
	replay.Header = req.Header.Clone()
	p.run(t, req, 200)
	p.run(t, replay, 401)
	if p.calls.Load() != 2 || p.invalidations != 1 {
		t.Fatal("invalid token retry")
	}
	for _, kind := range []string{"oa_template", "oa_subscribe"} {
		if got := p.run(t, signedSend(t, strings.Replace(oaBody, "oa_template", kind, 1)), 200); !strings.Contains(got, `"msgid":"9007199254740993"`) {
			t.Fatal(got)
		}
	}
	if p.calls.Load() != 4 {
		t.Fatal(p.calls.Load())
	}
}

func TestMessageAudit(t *testing.T) {
	for _, tc := range []struct {
		body, reply, result string
		want, sub           int
	}{
		{mpBody, `{"errcode":0}`, "accepted", 200, 0},
		{mpBody, `{"errcode":43101,"errmsg":"rawPrivate"}`, "rejected", 400, 40005},
		{mpBody, `{}`, "unknown", 502, 50203},
		{oaBody, `{"code":200,"data":{"accepted":true,"private":"veryPrivateID"}}`, "accepted", 200, 0},
		{oaBody, `{"code":400,"subCode":40005,"message":"rawPrivate"}`, "rejected", 400, 40005},
		{oaBody, `{"code":502,"subCode":50203,"message":"rawPrivate"}`, "unknown", 502, 50203},
	} {
		p := newSendProbe(t, tc.reply)
		old := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&p.logs, nil)))
		res := p.run(t, signedSend(t, tc.body), tc.want)
		slog.SetDefault(old)
		if len(p.audits) != 1 || p.calls.Load() != 1 {
			t.Fatal("expected one call and one audit")
		}
		a := p.audits[0]
		if a.Actor.Type != oplog.ActorAccessKey || a.Actor.ID != 8 || !strings.Contains(tc.body, `"appid":"`+a.Target.AppID+`"`) || *a.Target.TenantID != 1 ||
			a.Detail["result"] != tc.result || a.Detail["template_id"] != "tpl" || a.ErrorCode != tc.sub || tc.sub == 40005 && a.Detail["errcode"] != 43101 {
			t.Fatal(a)
		}
		data, _ := json.Marshal(a)
		for _, secret := range []string{"veryPrivateID", "veryPrivateText", "hiddenParam", "token-private", "rawPrivate", "ak_test", "test-secret"} {
			if strings.Contains(string(data)+p.logs.String()+res, secret) {
				t.Fatal("sensitive data leaked")
			}
		}
	}
}

func TestSendMessageBindingFailure(t *testing.T) {
	p := newSendProbe(t, "retry")
	for _, tc := range []struct {
		err  error
		code int
	}{
		{authorizer.ErrNotFound, 40301},
		{errors.New("private database error"), 50200},
	} {
		p.bindingErr = tc.err
		body := p.run(t, signedSend(t, oaBody), tc.code/100)
		var res response
		if json.Unmarshal([]byte(body), &res) != nil || res.SubCode != tc.code || strings.Contains(body, "private") || p.calls.Load() != 0 {
			t.Fatal(body, p.calls.Load())
		}
	}
}

func TestKeyTargetBoundary(t *testing.T) {
	p := newSendProbe(t, "retry")
	p.denyTarget = true
	p.run(t, signedSend(t, mpBody), 200)
	without := strings.Replace(oaBody, `"miniprogram":{"appid":"wxM","pagepath":"pages/a"},`, "", 1)
	p.run(t, signedSend(t, without), 200)
	p.run(t, signedSend(t, strings.Replace(without, `"data":`, `"url":"https://example.com","data":`, 1)), 200)
	p.run(t, signedSend(t, oaBody), 403)
	p.denyTarget = false
	p.off = true
	p.run(t, signedSend(t, oaBody), 403)
	p.off = false
	p.revoked = true
	p.run(t, signedSend(t, oaBody), 403)
	if p.calls.Load() != 4 { // 小程序自动重试一次，服务号无跳转和网页跳转各一次
		t.Fatal("unexpected deliveries", p.calls.Load())
	}
}
