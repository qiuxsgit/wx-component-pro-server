package dispatch_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/dispatch"
)

const (
	fwAppID  = "wxfwappid0000001"
	fwSecret = "wxc_ep_" +
		"aaaaaaaabbbbbbbbccccccccddddddddeeeeeeeeffffffff00000000111111112"
)

// staticResolver 顶替 dispatch.Service，只回一份固定配置或一个固定错误。
type staticResolver struct {
	ep  *dispatch.Endpoint
	err error
}

func (r staticResolver) ResolveDelivery(context.Context, string, *int64) (*dispatch.Endpoint, error) {
	if r.err != nil {
		return nil, r.err
	}
	return r.ep, nil
}

func newForwarder(t *testing.T, url string, timeout time.Duration) *dispatch.Forwarder {
	t.Helper()
	return dispatch.NewForwarder(dispatch.ForwarderDeps{
		Endpoints: staticResolver{ep: &dispatch.Endpoint{
			AuthorizerAppID: fwAppID,
			URL:             url,
			Secret:          fwSecret,
			Enabled:         true,
		}},
		Timeout: timeout,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
}

// textMessage 是一条公众号文本私信，字段集刻意超出 callback.Message 声明的范围
// （MyCustomField）——用来钉住「Body 是明文原文、不重新序列化」这条。
const textMessage = `<xml><ToUserName><![CDATA[gh_abc]]></ToUserName>` +
	`<FromUserName><![CDATA[oUser001]]></FromUserName>` +
	`<CreateTime>1755400000</CreateTime>` +
	`<MsgType><![CDATA[text]]></MsgType>` +
	`<Content><![CDATA[你好]]></Content>` +
	`<MsgId>24000000123456789</MsgId>` +
	`<MyCustomField><![CDATA[keepme]]></MyCustomField></xml>`

func newMessage() *callback.Message {
	return &callback.Message{
		MsgType:         "text",
		MsgID:           "24000000123456789",
		FromUserName:    "oUser001",
		ToUserName:      "gh_abc",
		AuthorizerAppid: fwAppID,
		Raw:             []byte(textMessage),
	}
}

func newDelivery() callback.Delivery {
	return callback.Delivery{
		EventID:        10086,
		IdempotencyKey: "msg:24000000123456789",
		Attempt:        callback.AttemptInitial,
	}
}

// referenceSign 是**独立写的**验签实现，刻意不复用 dispatch.Sign ——
// 复用被测代码只能证明「代码等于自己」。这份直接照 §7.2 的公式抄：
//
//	signingString = timestamp + "\n" + nonce + "\n" + hex(SHA256(body))
//	signature     = hex(HMAC_SHA256(secret, signingString))
func referenceSign(secret, timestamp, nonce string, body []byte) string {
	digest := sha256.Sum256(body)
	h := hmac.New(sha256.New, []byte(secret))
	h.Write([]byte(timestamp))
	h.Write([]byte{'\n'})
	h.Write([]byte(nonce))
	h.Write([]byte{'\n'})
	h.Write([]byte(hex.EncodeToString(digest[:])))
	return hex.EncodeToString(h.Sum(nil))
}

// 全套请求头 + 签名 + body 原样，一条用例钉住整个转发契约。
func TestForwardSendsFullContractAndValidSignature(t *testing.T) {
	var gotHeader http.Header
	var gotBody []byte
	var gotMethod, gotContentType string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotContentType = r.Header.Get("Content-Type")
		gotHeader = r.Header.Clone()
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	f := newForwarder(t, srv.URL, time.Second)
	if _, err := f.HandleWithReply(context.Background(), newMessage(), newDelivery()); err != nil {
		t.Fatalf("HandleWithReply() error = %v", err)
	}

	if gotMethod != http.MethodPost {
		t.Errorf("method = %q, want POST", gotMethod)
	}
	if !strings.HasPrefix(gotContentType, "application/xml") {
		t.Errorf("Content-Type = %q, want application/xml", gotContentType)
	}
	// **逐字节原样**：MyCustomField 不在 Message 结构体里，重新序列化就会丢。
	if string(gotBody) != textMessage {
		t.Errorf("body 与明文原文不一致\n got: %s\nwant: %s", gotBody, textMessage)
	}

	want := map[string]string{
		dispatch.HeaderAppID:          fwAppID,
		dispatch.HeaderEventID:        "10086",
		dispatch.HeaderIdempotencyKey: "msg:24000000123456789",
		dispatch.HeaderMsgType:        "text",
		dispatch.HeaderDelivery:       "initial",
	}
	for k, v := range want {
		if got := gotHeader.Get(k); got != v {
			t.Errorf("头 %s = %q, want %q", k, got, v)
		}
	}
	// MsgType=text 时不该有 X-Wxc-Event。
	if got := gotHeader.Get(dispatch.HeaderEvent); got != "" {
		t.Errorf("头 %s = %q, want 空（非 event 报文）", dispatch.HeaderEvent, got)
	}
	if got := gotHeader.Get("User-Agent"); !strings.HasPrefix(got, "wx-component-pro/") {
		t.Errorf("User-Agent = %q, want wx-component-pro/<version>", got)
	}

	ts := gotHeader.Get(dispatch.HeaderTimestamp)
	nonce := gotHeader.Get(dispatch.HeaderNonce)
	if len(nonce) != 16 {
		t.Errorf("nonce = %q, want 16 个 hex 字符（8 字节）", nonce)
	}
	if got, want := gotHeader.Get(dispatch.HeaderSignature),
		referenceSign(fwSecret, ts, nonce, []byte(textMessage)); got != want {
		t.Errorf("签名 = %q, want %q（与独立实现比对）", got, want)
	}
}

// event 类报文要额外带 X-Wxc-Event，让下游免解 XML 即可路由。
func TestForwardSetsEventHeaderForEventMessages(t *testing.T) {
	var gotEvent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotEvent = r.Header.Get(dispatch.HeaderEvent)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	m := newMessage()
	m.MsgType = "event"
	m.Event = "subscribe"

	f := newForwarder(t, srv.URL, time.Second)
	if _, err := f.HandleWithReply(context.Background(), m, newDelivery()); err != nil {
		t.Fatalf("HandleWithReply() error = %v", err)
	}
	if gotEvent != "subscribe" {
		t.Errorf("头 %s = %q, want subscribe", dispatch.HeaderEvent, gotEvent)
	}
}

// 三种 Attempt 都要如实出现在 X-Wxc-Delivery 上 —— 下游靠它区分
// 「新消息」与「我可能已处理过」。
func TestForwardPassesDeliveryAttempt(t *testing.T) {
	for _, attempt := range []callback.Attempt{
		callback.AttemptInitial, callback.AttemptRetry, callback.AttemptReplay,
	} {
		var got string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = r.Header.Get(dispatch.HeaderDelivery)
			w.WriteHeader(http.StatusOK)
		}))

		d := newDelivery()
		d.Attempt = attempt
		f := newForwarder(t, srv.URL, time.Second)
		if _, err := f.HandleWithReply(context.Background(), newMessage(), d); err != nil {
			t.Fatalf("%s: HandleWithReply() error = %v", attempt, err)
		}
		srv.Close()

		if got != string(attempt) {
			t.Errorf("头 %s = %q, want %q", dispatch.HeaderDelivery, got, attempt)
		}
	}
}

// 回包解读的全部分支（设计 §7.3）。
func TestForwardInterpretsDownstreamResponse(t *testing.T) {
	const replyXML = `<xml><ToUserName><![CDATA[oUser001]]></ToUserName>` +
		`<MsgType><![CDATA[text]]></MsgType><Content><![CDATA[收到]]></Content></xml>`

	tests := []struct {
		name      string
		status    int
		body      string
		wantReply string
		wantErr   bool
	}{
		{name: "200 + 空 body", status: 200, body: ""},
		{name: "200 + success", status: 200, body: "success"},
		{name: "200 + SUCCESS 不分大小写", status: 200, body: "SUCCESS"},
		{name: "200 + 前后空白的 success", status: 200, body: "\n success \t"},
		{name: "200 + XML 回复", status: 200, body: replyXML, wantReply: replyXML},
		// 最要紧的一条：下游挂掉时反代常返 200 + 错误页/JSON。
		// 宽容解析会把它当「处理成功、无需回复」，消息静默消失而流水显示绿色。
		{name: "200 + 垃圾 JSON 算失败", status: 200, body: `{"code":500,"msg":"boom"}`, wantErr: true},
		{name: "200 + HTML 错误页算失败", status: 200, body: "<html><body>502</body></html>", wantErr: true},
		{name: "500", status: 500, body: "internal error", wantErr: true},
		{name: "404", status: 404, body: "not found", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			f := newForwarder(t, srv.URL, time.Second)
			reply, err := f.HandleWithReply(context.Background(), newMessage(), newDelivery())

			if tc.wantErr {
				if err == nil {
					t.Fatalf("error = nil, want non-nil（body=%q）", tc.body)
				}
				return
			}
			if err != nil {
				t.Fatalf("error = %v, want nil", err)
			}
			if string(reply) != tc.wantReply {
				t.Fatalf("reply = %q, want %q", reply, tc.wantReply)
			}
		})
	}
}

// 3xx 按失败处理，且**不跟随**：签名头会被原样带到重定向目标（可能是完全不同的主机）。
func TestForwardDoesNotFollowRedirects(t *testing.T) {
	var targetHits int
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits++
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer srv.Close()

	f := newForwarder(t, srv.URL, time.Second)
	if _, err := f.HandleWithReply(context.Background(), newMessage(), newDelivery()); err == nil {
		t.Fatal("error = nil, want 3xx 按失败处理")
	}
	if targetHits != 0 {
		t.Fatalf("重定向目标被打了 %d 次, want 0（禁止跟随，否则签名头会漏给别的主机）", targetHits)
	}
}

// 超时：整体超时到了就失败，不做本地重试（重推就是重试）。
func TestForwardTimesOut(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	defer func() {
		close(release)
		srv.Close()
	}()

	f := newForwarder(t, srv.URL, 80*time.Millisecond)
	started := time.Now()
	if _, err := f.HandleWithReply(context.Background(), newMessage(), newDelivery()); err == nil {
		t.Fatal("error = nil, want 超时")
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("耗时 %v，超时似乎没生效", elapsed)
	}
}

// 连接被拒（下游根本没起）也是普通失败：让流水标失败、让微信重推。
func TestForwardOnConnectionRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close() // 先关掉，端口上没人监听

	f := newForwarder(t, url, 500*time.Millisecond)
	_, err := f.HandleWithReply(context.Background(), newMessage(), newDelivery())
	if err == nil {
		t.Fatal("error = nil, want 连接失败")
	}
	// 它**不该**是 SkipError：连不上是可能恢复的，重推有价值。
	var skip *callback.SkipError
	if errors.As(err, &skip) {
		t.Fatalf("连接失败被当成了「决定不处理」: %v", err)
	}
}

// 三种「重推多少次结果都一样」的情形必须回 SkipError，且理由文案要能区分。
func TestForwardSkipsWhenNothingToDo(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	tests := []struct {
		name       string
		resolver   dispatch.EndpointResolver
		appIDEmpty bool
		wantIn     string
	}{
		{
			name:     "未配置地址",
			resolver: staticResolver{err: dispatch.ErrNoEndpoint},
			wantIn:   "未配置事件下推地址",
		},
		{
			name:     "已停用",
			resolver: staticResolver{err: dispatch.ErrDisabled},
			wantIn:   "事件下推已停用",
		},
		{
			name:       "缺 appid",
			resolver:   staticResolver{err: dispatch.ErrNoEndpoint},
			appIDEmpty: true,
			wantIn:     "appid 缺失",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := dispatch.NewForwarder(dispatch.ForwarderDeps{
				Endpoints: tc.resolver, Logger: logger,
			})
			m := newMessage()
			if tc.appIDEmpty {
				m.AuthorizerAppid = ""
			}

			_, err := f.HandleWithReply(context.Background(), m, newDelivery())
			var skip *callback.SkipError
			if !errors.As(err, &skip) {
				t.Fatalf("err = %v (%T), want *callback.SkipError", err, err)
			}
			if !strings.Contains(skip.Reason, tc.wantIn) {
				t.Fatalf("Reason = %q, want 含 %q", skip.Reason, tc.wantIn)
			}
			// Reason 会原样进 process_error，不该带包装前缀。
			if strings.Contains(skip.Reason, "dispatch:") {
				t.Fatalf("Reason = %q, 不该带包名前缀（它直接进 process_error 给人看）", skip.Reason)
			}
		})
	}
}

func TestForwarderSelectsPublicTransportForTenantDestination(t *testing.T) {
	var requests atomic.Int32
	downstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { requests.Add(1); w.WriteHeader(204) }))
	defer downstream.Close()
	ep := &dispatch.Endpoint{AuthorizerAppID: fwAppID, URL: strings.Replace(downstream.URL, "127.0.0.1", "localhost", 1), Secret: fwSecret}
	f := dispatch.NewForwarder(dispatch.ForwarderDeps{Endpoints: staticResolver{ep: ep}, Logger: slog.Default(), Timeout: time.Second})
	if _, err := f.HandleWithReply(context.Background(), newMessage(), newDelivery()); err != nil || requests.Load() != 1 {
		t.Fatalf("platform delivery count %d error %v", requests.Load(), err)
	}
	ep.PublicOnly = true
	_, err := f.HandleWithReply(context.Background(), newMessage(), newDelivery())
	var invalid *dispatch.InvalidURLError
	if !errors.As(err, &invalid) || requests.Load() != 1 {
		t.Fatalf("tenant delivery count %d error %v", requests.Load(), err)
	}
}
