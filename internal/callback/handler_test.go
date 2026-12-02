package callback_test

import (
	"bytes"
	"encoding/xml"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxcrypto"
)

func init() {
	gin.SetMode(gin.TestMode)
}

// newGinTestHandler 用真实 NewPipeline + recordingRepo 组装一个可测试的 Gin 引擎，
// 路由形态与生产一致：POST /wx/callback/:appid。
func newGinTestHandler(t *testing.T, repo callback.EventStore) (*gin.Engine, *wxcrypto.Crypto) {
	t.Helper()
	p, c := newPipeline(t, repo)
	p.Register("component_verify_ticket", &countingHandler{})

	r := gin.New()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	r.POST("/wx/callback/:appid", callback.NewGinHandler(
		func() *callback.Pipeline { return p }, callback.SourceComponent, logger))
	return r, c
}

func doCallback(t *testing.T, r *gin.Engine, path string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

// TestNewGinHandlerPrefersMsgSignatureOverSignature 验证 msg_signature 优先：
// 同时携带有效 msg_signature 与无效 signature 时，应采用 msg_signature，验签通过并落库。
func TestNewGinHandlerPrefersMsgSignatureOverSignature(t *testing.T) {
	repo := &recordingRepo{}
	r, c := newGinTestHandler(t, repo)

	in := buildIncoming(t, c, testAppID, ticketXML)
	q := url.Values{}
	q.Set("msg_signature", in.Signature) // 有效签名，应被采用
	q.Set("signature", "deadbeef")       // 无效，若被误用则验签必失败
	q.Set("timestamp", in.Timestamp)
	q.Set("nonce", in.Nonce)

	rec := doCallback(t, r, "/wx/callback/"+testAppID+"?"+q.Encode(), in.Body)

	if rec.Code != http.StatusOK || rec.Body.String() != "success" {
		t.Fatalf("响应 = %d %q, want 200 success", rec.Code, rec.Body.String())
	}
	if len(repo.events) != 1 {
		t.Fatalf("落库条数 = %d, want 1（说明 msg_signature 被优先采用且验签通过）", len(repo.events))
	}
}

// TestNewGinHandlerRejectsWhenMsgSignatureMissing 验证 I-4：微信从不会发送
// 「只有 signature 没有 msg_signature」的报文——signature 是三元算法（不含 encrypt），
// 而管线统一按四元算法校验，拿真实的 signature 值去校验必然失败。所以 msg_signature
// 缺失时应直接拒绝进入管线（不伪装成"验签失败"），但仍须回复明文 success（不能让微信重推）。
func TestNewGinHandlerRejectsWhenMsgSignatureMissing(t *testing.T) {
	repo := &recordingRepo{}
	r, c := newGinTestHandler(t, repo)

	in := buildIncoming(t, c, testAppID, ticketXML)
	q := url.Values{}
	q.Set("signature", in.Signature) // 只有 signature，无 msg_signature
	q.Set("timestamp", in.Timestamp)
	q.Set("nonce", in.Nonce)

	rec := doCallback(t, r, "/wx/callback/"+testAppID+"?"+q.Encode(), in.Body)

	if rec.Code != http.StatusOK || rec.Body.String() != "success" {
		t.Fatalf("响应 = %d %q, want 200 success", rec.Code, rec.Body.String())
	}
	if len(repo.events) != 0 {
		t.Fatalf("缺少 msg_signature 时不应进入管线, 落库 %d 条, want 0", len(repo.events))
	}
}

// TestNewGinHandlerAlwaysReturnsSuccess 验证无论管线内部处理成败，
// HTTP 层都必须无条件回明文 success —— 否则微信会重推。这里用错误签名制造内部失败。
func TestNewGinHandlerAlwaysReturnsSuccess(t *testing.T) {
	repo := &recordingRepo{}
	r, c := newGinTestHandler(t, repo)

	in := buildIncoming(t, c, testAppID, ticketXML)
	q := url.Values{}
	q.Set("msg_signature", "deadbeef") // 故意错误，触发验签失败
	q.Set("timestamp", in.Timestamp)
	q.Set("nonce", in.Nonce)

	rec := doCallback(t, r, "/wx/callback/"+testAppID+"?"+q.Encode(), in.Body)

	if rec.Code != http.StatusOK || rec.Body.String() != "success" {
		t.Fatalf("响应 = %d %q, want 200 success（无论成败都应回明文 success）", rec.Code, rec.Body.String())
	}
	if len(repo.events) != 0 {
		t.Fatalf("验签失败仍落库 %d 条, want 0", len(repo.events))
	}
}

// TestNewGinHandlerLimitsBodySize 验证超大 body 不会把进程拖垮：
// handler 用 io.LimitReader 截断到 maxCallbackBody，即便收到远超限制的垃圾数据，
// 也应快速、无 panic 地返回明文 success。
func TestNewGinHandlerLimitsBodySize(t *testing.T) {
	repo := &recordingRepo{}
	r, _ := newGinTestHandler(t, repo)

	// 远超 maxCallbackBody（64KB）的垃圾 body。
	oversized := bytes.Repeat([]byte("A"), 256*1024)

	rec := doCallback(t, r, "/wx/callback/"+testAppID, oversized)

	if rec.Code != http.StatusOK || rec.Body.String() != "success" {
		t.Fatalf("响应 = %d %q, want 200 success", rec.Code, rec.Body.String())
	}
	if len(repo.events) != 0 {
		t.Fatalf("截断后的垃圾 body 不应落库, got %d 条", len(repo.events))
	}
}

// 未初始化时回调必须照样回 success：回别的会让微信持续重推。
func TestNewGinHandlerReturnsSuccessWhenUninitialized(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	r := gin.New()
	r.POST("/wx/callback/:appid", callback.NewGinHandler(
		func() *callback.Pipeline { return nil }, callback.SourceComponent, logger))

	req := httptest.NewRequest(http.MethodPost, "/wx/callback/wxtest?msg_signature=sig&timestamp=1&nonce=n",
		strings.NewReader("<xml></xml>"))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if got := w.Body.String(); got != "success" {
		t.Fatalf("body = %q, want %q", got, "success")
	}
}

// ---------------------------------------------------------------- 三条出口

// newAuthorizerGinHandler 组一个**授权方**回调的 Gin 引擎（Source=2），
// 兜底槽位可注入，用来驱动 HTTP 层的三条出口。
func newAuthorizerGinHandler(
	t *testing.T, repo callback.EventStore, fb callback.ReplyingHandler,
) (*gin.Engine, *wxcrypto.Crypto) {
	t.Helper()
	p, c := newPipeline(t, repo)
	if fb != nil {
		p.SetAuthorizerFallback(fb)
	}

	r := gin.New()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	r.POST("/wx/isv/app/:appid/callback", callback.NewGinHandler(
		func() *callback.Pipeline { return p }, callback.SourceAuthorizer, logger))
	return r, c
}

// doAuthorizerCallback 发一条带完整签名参数的授权方回调。
func doAuthorizerCallback(
	t *testing.T, r *gin.Engine, in callback.Incoming,
) *httptest.ResponseRecorder {
	t.Helper()
	q := url.Values{}
	q.Set("msg_signature", in.Signature)
	q.Set("timestamp", in.Timestamp)
	q.Set("nonce", in.Nonce)

	req := httptest.NewRequest(http.MethodPost,
		"/wx/isv/app/wxauthorizer00001/callback?"+q.Encode(), bytes.NewReader(in.Body))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

// 出口一：处理器失败 → **空 body**，让微信 5 秒后重推。
// 这是「/wx 恒返 success」那条规则自本轮起唯一的例外。
func TestNewGinHandlerWritesEmptyBodyWhenRetriable(t *testing.T) {
	repo := &recordingRepo{}
	r, c := newAuthorizerGinHandler(t, repo, &replyingFallback{err: errHandlerBoom})

	in := authorizerIncoming(t, c, testAppID, textMsgXML)
	rec := doAuthorizerCallback(t, r, in)

	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP = %d, want 200（微信只看 body）", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("body = %q, want 空（空 body 才会让微信重推）", rec.Body.String())
	}
}

// 出口二：下游给了回复 → 写加密 XML 回包，且 MsgSignature 必须验得过。
func TestNewGinHandlerWritesEncryptedReply(t *testing.T) {
	const replyPlain = `<xml><ToUserName><![CDATA[oUser001]]></ToUserName>` +
		`<MsgType><![CDATA[text]]></MsgType><Content><![CDATA[收到]]></Content></xml>`

	repo := &recordingRepo{}
	r, c := newAuthorizerGinHandler(t, repo, &replyingFallback{reply: []byte(replyPlain)})

	in := authorizerIncoming(t, c, testAppID, textMsgXML)
	rec := doAuthorizerCallback(t, r, in)

	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/xml") {
		t.Fatalf("Content-Type = %q, want application/xml", ct)
	}

	var env struct {
		Encrypt      string `xml:"Encrypt"`
		MsgSignature string `xml:"MsgSignature"`
		TimeStamp    string `xml:"TimeStamp"`
		Nonce        string `xml:"Nonce"`
	}
	if err := xml.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("回包不是合法 XML: %v\n%s", err, rec.Body.String())
	}
	if !wxcrypto.VerifySignature(testToken, env.TimeStamp, env.Nonce, env.Encrypt, env.MsgSignature) {
		t.Fatal("回包的 MsgSignature 验不过 —— 微信会直接丢弃")
	}
	plain, _, err := c.Decrypt(env.Encrypt)
	if err != nil {
		t.Fatalf("解回包密文失败: %v", err)
	}
	if string(plain) != replyPlain {
		t.Fatalf("回包明文 = %s, want %s", plain, replyPlain)
	}
}

// 出口三：其余一切（这里用「下游没给回复」）→ 明文 success。
func TestNewGinHandlerWritesSuccessWhenNoReply(t *testing.T) {
	repo := &recordingRepo{}
	r, c := newAuthorizerGinHandler(t, repo, &replyingFallback{})

	rec := doAuthorizerCallback(t, r, authorizerIncoming(t, c, testAppID, textMsgXML))

	if rec.Code != http.StatusOK || rec.Body.String() != "success" {
		t.Fatalf("响应 = %d %q, want 200 success", rec.Code, rec.Body.String())
	}
}

// 没挂兜底槽位时，授权方业务消息只落库标 skipped，仍回 success。
// 这条保证「下推没上线」与「下推上线了但没配地址」在 HTTP 层表现一致。
func TestNewGinHandlerWritesSuccessWithoutFallback(t *testing.T) {
	repo := &recordingRepo{}
	r, c := newAuthorizerGinHandler(t, repo, nil)

	rec := doAuthorizerCallback(t, r, authorizerIncoming(t, c, testAppID, textMsgXML))

	if rec.Code != http.StatusOK || rec.Body.String() != "success" {
		t.Fatalf("响应 = %d %q, want 200 success", rec.Code, rec.Body.String())
	}
	if repo.markedStatus != callback.StatusSkipped {
		t.Fatalf("markedStatus = %d, want StatusSkipped", repo.markedStatus)
	}
}
