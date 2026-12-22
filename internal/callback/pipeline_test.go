package callback_test

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/officialreply"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxcrypto"
)

const (
	testToken  = "mytoken"
	testAESKey = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ"
	testAppID  = "wx1234567890abcdef"
)

// recordingRepo 记录落库调用，替代真实 MySQL。
type recordingRepo struct {
	events []*callback.Event
	// mode 是 InsertOrReclaim 恒定返回的结局，零值即 ModeFresh。
	mode callback.InsertMode
	// insertErr 非空时 InsertOrReclaim 直接失败，用于验「落库失败要重推」。
	insertErr error

	// markCalls/markedID/markedStatus/markedErr 记录 MarkProcessed 的调用情况，
	// 供断言处理状态是否被正确标记。
	markCalls    int
	markedID     int64
	markedStatus int8
	markedErr    string
}

func (r *recordingRepo) InsertOrReclaim(_ context.Context, e *callback.Event) (callback.InsertMode, error) {
	if r.insertErr != nil {
		return 0, r.insertErr
	}
	if r.mode == callback.ModeSkip {
		return callback.ModeSkip, nil
	}
	e.ID = int64(len(r.events) + 1)
	r.events = append(r.events, e)
	return r.mode, nil
}

func (r *recordingRepo) MarkProcessed(_ context.Context, id int64, status int8, processErr string) error {
	r.markCalls++
	r.markedID = id
	r.markedStatus = status
	r.markedErr = processErr
	return nil
}

// countingHandler 记录被调用次数。
type countingHandler struct {
	calls    int
	lastType string
}

func (h *countingHandler) Handle(_ context.Context, m *callback.Message) error {
	h.calls++
	h.lastType = m.InfoType
	return nil
}

// setNXFailingCache 包一层 cache.Cache，让 SetNX 恒定返回错误、其余方法透传给内部实现，
// 用于验证 I-2b：幂等判定写 Redis 失败时，管线应降级到 DB 唯一键兜底而非直接丢弃事件。
type setNXFailingCache struct {
	cache.Cache
	err error
}

func (c *setNXFailingCache) SetNX(context.Context, string, string, time.Duration) (bool, error) {
	return false, c.err
}

// errHandlerBoom 是 failingHandler 恒定返回的错误，供 errors.Is 断言。
var errHandlerBoom = errors.New("boom: handler 处理失败")

// failingHandler 恒定返回错误，用于验证管线对 handler 失败的处理分支。
type failingHandler struct{}

func (failingHandler) Handle(context.Context, *callback.Message) error {
	return errHandlerBoom
}

func newPipeline(t *testing.T, repo callback.EventStore) (*callback.Pipeline, *wxcrypto.Crypto) {
	t.Helper()
	c, err := wxcrypto.New(testToken, testAESKey, testAppID)
	if err != nil {
		t.Fatalf("wxcrypto.New() error = %v", err)
	}
	return callback.NewPipeline(callback.PipelineDeps{
		Crypto: c,
		Repo:   repo,
		MC:     cache.NewLocal(),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}), c
}

// buildIncoming 构造一条与微信同构的加密投递。
func buildIncoming(t *testing.T, c *wxcrypto.Crypto, appID, innerXML string) callback.Incoming {
	t.Helper()
	encrypted, err := c.Encrypt([]byte(innerXML), appID)
	if err != nil {
		t.Fatalf("Encrypt() error = %v", err)
	}
	const ts, nonce = "1409304348", "abc123"
	return callback.Incoming{
		Source:    callback.SourceComponent,
		Signature: wxcrypto.Sign(testToken, ts, nonce, encrypted),
		Timestamp: ts,
		Nonce:     nonce,
		Body: []byte("<xml><AppId><![CDATA[" + appID + "]]></AppId><Encrypt><![CDATA[" +
			encrypted + "]]></Encrypt></xml>"),
	}
}

const ticketXML = `<xml><AppId><![CDATA[wx1234567890abcdef]]></AppId>` +
	`<CreateTime>1413192605</CreateTime>` +
	`<InfoType><![CDATA[component_verify_ticket]]></InfoType>` +
	`<ComponentVerifyTicket><![CDATA[ticket@@@abc]]></ComponentVerifyTicket></xml>`

func TestProcessRoutesToHandlerAndPersists(t *testing.T) {
	repo := &recordingRepo{}
	p, c := newPipeline(t, repo)

	h := &countingHandler{}
	p.Register("component_verify_ticket", h)

	res, err := p.Process(context.Background(), buildIncoming(t, c, testAppID, ticketXML))
	if err != nil {
		t.Fatalf("Process() error = %v", err)
	}
	if res.Retriable || len(res.Reply) > 0 {
		t.Fatalf("Result = %+v, want 零值（成功即回明文 success）", res)
	}

	if h.calls != 1 || h.lastType != "component_verify_ticket" {
		t.Fatalf("handler calls = %d lastType = %q, want 1 component_verify_ticket", h.calls, h.lastType)
	}
	if len(repo.events) != 1 {
		t.Fatalf("落库条数 = %d, want 1", len(repo.events))
	}
	if got := string(repo.events[0].Payload); !strings.Contains(got, "ticket@@@abc") {
		t.Fatalf("payload = %s, want 含全量 ticket 明文", got)
	}
}

func TestProcessRejectsBadSignature(t *testing.T) {
	repo := &recordingRepo{}
	p, c := newPipeline(t, repo)

	in := buildIncoming(t, c, testAppID, ticketXML)
	in.Signature = "deadbeef"

	res, err := p.Process(context.Background(), in)
	if err == nil {
		t.Fatal("Process() error = nil, want 验签失败")
	}
	// 验签失败**不重推**：重推多少次结果都一样。
	if res.Retriable {
		t.Fatal("Retriable = true, want false（验签失败重推无用）")
	}
	if len(repo.events) != 0 {
		t.Fatalf("验签失败仍落库 %d 条, want 0", len(repo.events))
	}
}

func TestProcessIgnoresForeignAppID(t *testing.T) {
	repo := &recordingRepo{}
	p, c := newPipeline(t, repo)
	h := &countingHandler{}
	p.Register("component_verify_ticket", h)

	// 解出的 AppId 与本服务配置不一致：直接忽略，防串数据。
	foreign := strings.ReplaceAll(ticketXML, testAppID, "wxOTHERAPPID")
	res, err := p.Process(context.Background(), buildIncoming(t, c, "wxOTHERAPPID", foreign))
	if err != nil {
		t.Fatalf("Process() error = %v, want nil（忽略而非报错）", err)
	}
	if res.Retriable {
		t.Fatal("Retriable = true, want false")
	}
	if h.calls != 0 {
		t.Fatalf("handler calls = %d, want 0", h.calls)
	}
	if len(repo.events) != 0 {
		t.Fatalf("异己 appid 仍落库 %d 条, want 0", len(repo.events))
	}
}

func TestProcessSkipsDuplicateDelivery(t *testing.T) {
	repo := &recordingRepo{}
	p, c := newPipeline(t, repo)
	h := &countingHandler{}
	p.Register("component_verify_ticket", h)

	in := buildIncoming(t, c, testAppID, ticketXML)
	if _, err := p.Process(context.Background(), in); err != nil {
		t.Fatalf("首次 Process() error = %v", err)
	}
	// 同一报文重投：Redis 幂等键已存在，不应再次路由。
	res, err := p.Process(context.Background(), in)
	if err != nil {
		t.Fatalf("重复 Process() error = %v", err)
	}
	if res.Retriable {
		t.Fatal("Retriable = true, want false（幂等命中不该重推）")
	}
	if h.calls != 1 {
		t.Fatalf("handler calls = %d, want 1（重复投递应跳过）", h.calls)
	}
}

func TestProcessUnknownInfoTypeIsNotAnError(t *testing.T) {
	repo := &recordingRepo{}
	p, _ := newPipeline(t, repo)

	c, err := wxcrypto.New(testToken, testAESKey, testAppID)
	if err != nil {
		t.Fatalf("wxcrypto.New() error = %v", err)
	}
	unknown := strings.ReplaceAll(ticketXML, "component_verify_ticket", "brand_new_event")

	res, err := p.Process(context.Background(), buildIncoming(t, c, testAppID, unknown))
	if err != nil {
		t.Fatalf("Process() error = %v, want nil（未知类型只落库+标跳过）", err)
	}
	if res.Retriable {
		t.Fatal("Retriable = true, want false（无处理器重推无用）")
	}
	if len(repo.events) != 1 {
		t.Fatalf("落库条数 = %d, want 1", len(repo.events))
	}
	// 未注册的类型要标 skipped 并写明理由 —— 停在 received 就与「正在处理中」混了。
	if repo.markedStatus != callback.StatusSkipped {
		t.Fatalf("markedStatus = %d, want StatusSkipped(%d)", repo.markedStatus, callback.StatusSkipped)
	}
	if !strings.Contains(repo.markedErr, "未注册的回调类型") {
		t.Fatalf("markedErr = %q, want 含「未注册的回调类型」", repo.markedErr)
	}
}

// TestProcessSkipsOnDBFallbackIdempotency 验证 DB 唯一键兜底幂等：
// Redis SetNX 第一道放行（首次投递），repo.Insert 返回 (false, nil) 命中兜底时，
// Process 应静默跳过，既不报错也不路由到 handler。
func TestProcessSkipsOnDBFallbackIdempotency(t *testing.T) {
	repo := &recordingRepo{mode: callback.ModeSkip}
	p, c := newPipeline(t, repo)
	h := &countingHandler{}
	p.Register("component_verify_ticket", h)

	if _, err := p.Process(context.Background(), buildIncoming(t, c, testAppID, ticketXML)); err != nil {
		t.Fatalf("Process() error = %v, want nil（DB 兜底幂等命中不是错误）", err)
	}
	if h.calls != 0 {
		t.Fatalf("handler calls = %d, want 0（DB 兜底命中应跳过路由）", h.calls)
	}
}

// TestProcessMarksFailedWhenHandlerErrors 验证 handler 返回错误时：
// Process 包装并返回该错误，且流水被标记为 StatusFailed。
func TestProcessMarksFailedWhenHandlerErrors(t *testing.T) {
	repo := &recordingRepo{}
	p, c := newPipeline(t, repo)
	p.Register("component_verify_ticket", failingHandler{})

	res, err := p.Process(context.Background(), buildIncoming(t, c, testAppID, ticketXML))
	if err == nil {
		t.Fatal("Process() error = nil, want handler 错误")
	}
	if !errors.Is(err, errHandlerBoom) {
		t.Fatalf("Process() error = %v, want 包含 errHandlerBoom", err)
	}
	// 这是唯一该重推的一支：报文已识别、已路由，处理器失败。
	if !res.Retriable {
		t.Fatal("Retriable = false, want true（处理器失败应让微信重推）")
	}

	if repo.markCalls != 1 {
		t.Fatalf("MarkProcessed 调用次数 = %d, want 1", repo.markCalls)
	}
	if repo.markedStatus != callback.StatusFailed {
		t.Fatalf("markedStatus = %d, want StatusFailed(%d)", repo.markedStatus, callback.StatusFailed)
	}
	if len(repo.events) != 1 || repo.markedID != repo.events[0].ID {
		t.Fatalf("markedID = %d, want 匹配落库事件 id %v", repo.markedID, repo.events)
	}
	if repo.markedErr != errHandlerBoom.Error() {
		t.Fatalf("markedErr = %q, want %q", repo.markedErr, errHandlerBoom.Error())
	}
}

// TestProcessDegradesToDBIdempotencyWhenCacheSetNXFails 验证 I-2b：Redis SetNX 失败时，
// 管线不应直接 return err 丢弃事件——DB 唯一键兜底本来就是为这种情况准备的。
// 应记 Warn 并继续往下走，把判重交给 repo.Insert 的唯一键。
func TestProcessDegradesToDBIdempotencyWhenCacheSetNXFails(t *testing.T) {
	repo := &recordingRepo{}
	cryp, err := wxcrypto.New(testToken, testAESKey, testAppID)
	if err != nil {
		t.Fatalf("wxcrypto.New() error = %v", err)
	}
	mc := &setNXFailingCache{Cache: cache.NewLocal(), err: errors.New("boom: redis down")}
	p := callback.NewPipeline(callback.PipelineDeps{
		Crypto: cryp,
		Repo:   repo,
		MC:     mc,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	h := &countingHandler{}
	p.Register("component_verify_ticket", h)

	if _, err := p.Process(context.Background(), buildIncoming(t, cryp, testAppID, ticketXML)); err != nil {
		t.Fatalf("Process() error = %v, want nil（SetNX 失败应降级而非直接返回错误）", err)
	}
	if h.calls != 1 {
		t.Fatalf("handler calls = %d, want 1（应继续往下走，由 DB 唯一键判重）", h.calls)
	}
	if len(repo.events) != 1 {
		t.Fatalf("落库条数 = %d, want 1", len(repo.events))
	}
}

// ---------------------------------------------------------------- 兜底转发与重推

// replyingFallback 顶替 dispatch.Forwarder：记下拿到的投递上下文，
// 按预置返回回复明文 / 错误 / SkipError。
type replyingFallback struct {
	calls        int
	lastDelivery callback.Delivery
	lastAppID    string
	reply        []byte
	err          error
}

func (f *replyingFallback) HandleWithReply(
	_ context.Context, m *callback.Message, d callback.Delivery,
) ([]byte, error) {
	f.calls++
	f.lastDelivery = d
	f.lastAppID = m.AuthorizerAppid
	return f.reply, f.err
}

// textMsgXML 是一条授权方业务消息（公众号文本私信）：没有 InfoType，
// MsgType=text，所以既不落 Register 也不落 RegisterEvent，只能进兜底槽位。
const textMsgXML = `<xml><AppId><![CDATA[wx1234567890abcdef]]></AppId>` +
	`<ToUserName><![CDATA[gh_abc]]></ToUserName>` +
	`<FromUserName><![CDATA[oUser001]]></FromUserName>` +
	`<CreateTime>1755400000</CreateTime>` +
	`<MsgType><![CDATA[text]]></MsgType>` +
	`<Content><![CDATA[你好]]></Content>` +
	`<MsgId>24000000123456789</MsgId></xml>`

// authorizerIncoming 构造一条**授权方**投递（Source=2 且带 URL 上的 appid）。
func authorizerIncoming(t *testing.T, c *wxcrypto.Crypto, appID, innerXML string) callback.Incoming {
	t.Helper()
	in := buildIncoming(t, c, appID, innerXML)
	in.Source = callback.SourceAuthorizer
	in.AuthorizerAppID = "wxauthorizer00001"
	return in
}

// 授权方的未注册报文要落到兜底转发器，并拿到完整的投递上下文。
func TestProcessRoutesUnregisteredAuthorizerMessageToFallback(t *testing.T) {
	repo := &recordingRepo{}
	p, c := newPipeline(t, repo)
	fb := &replyingFallback{}
	p.SetAuthorizerFallback(fb)

	res, err := p.Process(context.Background(), authorizerIncoming(t, c, testAppID, textMsgXML))
	if err != nil {
		t.Fatalf("Process() error = %v", err)
	}
	if res.Retriable || len(res.Reply) > 0 {
		t.Fatalf("Result = %+v, want 零值（下游没给回复即回 success）", res)
	}
	if fb.calls != 1 {
		t.Fatalf("兜底调用 = %d 次, want 1", fb.calls)
	}
	if fb.lastDelivery.EventID != repo.events[0].ID {
		t.Fatalf("Delivery.EventID = %d, want 落库行的 id %d",
			fb.lastDelivery.EventID, repo.events[0].ID)
	}
	if fb.lastDelivery.IdempotencyKey != "msg:24000000123456789" {
		t.Fatalf("Delivery.IdempotencyKey = %q, want msg:24000000123456789",
			fb.lastDelivery.IdempotencyKey)
	}
	if fb.lastDelivery.Attempt != callback.AttemptInitial {
		t.Fatalf("Delivery.Attempt = %q, want initial", fb.lastDelivery.Attempt)
	}
	// URL 路径上的 appid 必须补进报文 —— 授权方报文体里根本没有它。
	if fb.lastAppID != "wxauthorizer00001" {
		t.Fatalf("Message.AuthorizerAppid = %q, want wxauthorizer00001", fb.lastAppID)
	}
	if repo.markedStatus != callback.StatusSucceeded {
		t.Fatalf("markedStatus = %d, want StatusSucceeded", repo.markedStatus)
	}
}

// [重要] 兜底**只对 SourceAuthorizer 生效**：服务商全局的未知 InfoType
// 不该被投给某个授权方的下游。
func TestProcessFallbackOnlyAppliesToAuthorizerSource(t *testing.T) {
	repo := &recordingRepo{}
	p, c := newPipeline(t, repo)
	fb := &replyingFallback{}
	p.SetAuthorizerFallback(fb)

	// 服务商全局来源（Source=1）的未知 InfoType。
	unknown := strings.ReplaceAll(ticketXML, "component_verify_ticket", "brand_new_event")
	res, err := p.Process(context.Background(), buildIncoming(t, c, testAppID, unknown))
	if err != nil {
		t.Fatalf("Process() error = %v", err)
	}
	if res.Retriable {
		t.Fatal("Retriable = true, want false")
	}
	if fb.calls != 0 {
		t.Fatalf("兜底被调用了 %d 次, want 0（服务商全局事件不该下推给授权方）", fb.calls)
	}
	if repo.markedStatus != callback.StatusSkipped {
		t.Fatalf("markedStatus = %d, want StatusSkipped", repo.markedStatus)
	}
}

// 下游给了回复：管线要加密封装成可直接写给微信的回包，且签名可被独立验过。
func TestProcessSealsDownstreamReply(t *testing.T) {
	const replyPlain = `<xml><ToUserName><![CDATA[oUser001]]></ToUserName>` +
		`<MsgType><![CDATA[text]]></MsgType><Content><![CDATA[收到]]></Content></xml>`

	repo := &recordingRepo{}
	p, c := newPipeline(t, repo)
	p.SetAuthorizerFallback(&replyingFallback{reply: []byte(replyPlain)})

	in := authorizerIncoming(t, c, testAppID, textMsgXML)
	res, err := p.Process(context.Background(), in)
	if err != nil {
		t.Fatalf("Process() error = %v", err)
	}
	if len(res.Reply) == 0 {
		t.Fatal("Reply 为空, want 加密回包")
	}
	if res.Retriable {
		t.Fatal("Retriable = true, want false")
	}

	var env struct {
		Encrypt      string `xml:"Encrypt"`
		MsgSignature string `xml:"MsgSignature"`
		TimeStamp    string `xml:"TimeStamp"`
		Nonce        string `xml:"Nonce"`
	}
	if err := xml.Unmarshal(res.Reply, &env); err != nil {
		t.Fatalf("回包不是合法 XML: %v\n%s", err, res.Reply)
	}
	// 回包用的是**请求里的** timestamp / nonce。
	if env.TimeStamp != in.Timestamp || env.Nonce != in.Nonce {
		t.Fatalf("回包 timestamp/nonce = %q/%q, want %q/%q",
			env.TimeStamp, env.Nonce, in.Timestamp, in.Nonce)
	}
	if !wxcrypto.VerifySignature(testToken, env.TimeStamp, env.Nonce, env.Encrypt, env.MsgSignature) {
		t.Fatal("回包的 MsgSignature 验不过")
	}
	// 解出来必须是下游给的那段明文，且密文里的 appid 是**服务商 appid**。
	plain, appID, err := c.Decrypt(env.Encrypt)
	if err != nil {
		t.Fatalf("解回包密文失败: %v", err)
	}
	if string(plain) != replyPlain {
		t.Fatalf("回包明文 = %s, want %s", plain, replyPlain)
	}
	if appID != testAppID {
		t.Fatalf("回包密文里的 appid = %q, want 服务商 appid %q", appID, testAppID)
	}
}

// 兜底返回 SkipError：标 skipped、写明理由、**不重推**。
func TestProcessFallbackSkipIsNotRetriable(t *testing.T) {
	repo := &recordingRepo{}
	p, c := newPipeline(t, repo)
	p.SetAuthorizerFallback(&replyingFallback{
		err: callback.Skip("授权方 wxauthorizer00001 未配置事件下推地址"),
	})

	res, err := p.Process(context.Background(), authorizerIncoming(t, c, testAppID, textMsgXML))
	if err != nil {
		t.Fatalf("Process() error = %v, want nil（跳过不是错误）", err)
	}
	if res.Retriable {
		t.Fatal("Retriable = true, want false（地址不会在 20 秒重推窗口里被配上）")
	}
	if repo.markedStatus != callback.StatusSkipped {
		t.Fatalf("markedStatus = %d, want StatusSkipped(%d)", repo.markedStatus, callback.StatusSkipped)
	}
	// Reason 原样进 process_error，不带任何包装前缀。
	if repo.markedErr != "授权方 wxauthorizer00001 未配置事件下推地址" {
		t.Fatalf("markedErr = %q, want 决策理由原文", repo.markedErr)
	}
}

// 兜底返回普通错误（下游 500 / 超时）：标 failed 且**要重推**。
func TestProcessFallbackErrorIsRetriable(t *testing.T) {
	repo := &recordingRepo{}
	p, c := newPipeline(t, repo)
	p.SetAuthorizerFallback(&replyingFallback{err: errHandlerBoom})

	res, err := p.Process(context.Background(), authorizerIncoming(t, c, testAppID, textMsgXML))
	if err == nil {
		t.Fatal("Process() error = nil, want 转发失败")
	}
	if !res.Retriable {
		t.Fatal("Retriable = false, want true（下游可能恢复，重推有价值）")
	}
	if repo.markedStatus != callback.StatusFailed {
		t.Fatalf("markedStatus = %d, want StatusFailed", repo.markedStatus)
	}
}

// 落库本身失败（DB 抖动）是唯一值得重推的非处理器错误：什么都没存下来。
func TestProcessRetriableWhenInsertFails(t *testing.T) {
	repo := &recordingRepo{insertErr: errors.New("boom: db down")}
	p, c := newPipeline(t, repo)
	p.Register("component_verify_ticket", &countingHandler{})

	res, err := p.Process(context.Background(), buildIncoming(t, c, testAppID, ticketXML))
	if err == nil {
		t.Fatal("Process() error = nil, want 落库失败")
	}
	if !res.Retriable {
		t.Fatal("Retriable = false, want true（落库失败必须让微信重推）")
	}
	if repo.markCalls != 0 {
		t.Fatalf("MarkProcessed 被调了 %d 次, want 0（没有行可标）", repo.markCalls)
	}
}

// ModeReclaimed（微信重推抢到了原来那行 failed）：Attempt 必须是 retry，
// 下游据此知道「这条我可能已经处理过」。
func TestProcessReclaimedDeliversRetryAttempt(t *testing.T) {
	repo := &recordingRepo{mode: callback.ModeReclaimed}
	p, c := newPipeline(t, repo)
	fb := &replyingFallback{}
	p.SetAuthorizerFallback(fb)

	if _, err := p.Process(context.Background(),
		authorizerIncoming(t, c, testAppID, textMsgXML)); err != nil {
		t.Fatalf("Process() error = %v", err)
	}
	if fb.lastDelivery.Attempt != callback.AttemptRetry {
		t.Fatalf("Attempt = %q, want retry", fb.lastDelivery.Attempt)
	}
}

// 处理器失败时必须**先标库、再删幂等键**（设计 §6.3）。
// 反过来会留下一个窗口：重推在这中间到达，SetNX 放行但回查看到行还是 received，
// 于是 ModeSkip 白烧一次重推机会。
func TestProcessMarksFailedBeforeDeletingIdempotencyKey(t *testing.T) {
	repo := &recordingRepo{}
	mc := &orderTrackingCache{Cache: cache.NewLocal(), repo: repo}
	cryp, err := wxcrypto.New(testToken, testAESKey, testAppID)
	if err != nil {
		t.Fatalf("wxcrypto.New() error = %v", err)
	}
	p := callback.NewPipeline(callback.PipelineDeps{
		Crypto: cryp,
		Repo:   repo,
		MC:     mc,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	p.Register("component_verify_ticket", failingHandler{})

	if _, err := p.Process(context.Background(),
		buildIncoming(t, cryp, testAppID, ticketXML)); err == nil {
		t.Fatal("Process() error = nil, want handler 失败")
	}
	if !mc.deleted {
		t.Fatal("幂等键没被删 —— 重推会被 SetNX 拦住")
	}
	if mc.statusAtDelete != callback.StatusFailed {
		t.Fatalf("删键时库里状态 = %d, want StatusFailed(%d) —— 顺序反了",
			mc.statusAtDelete, callback.StatusFailed)
	}
}

// orderTrackingCache 在 Del 被调用的那一刻记下库里的处理状态，
// 用来证明「标库」确实发生在「删键」之前。
type orderTrackingCache struct {
	cache.Cache
	repo *recordingRepo

	deleted        bool
	statusAtDelete int8
}

func (c *orderTrackingCache) Del(ctx context.Context, key string) error {
	c.deleted = true
	c.statusAtDelete = c.repo.markedStatus
	return c.Cache.Del(ctx, key)
}

// 落库失败时**必须同时放掉幂等键**：只回空 body 而键还在，5 秒后的重推会被 SetNX
// 直接拦住（TTL 5 分钟 > 微信 20 秒窗口），那次重推白烧、事件照样丢。
// 「回空 body 让微信重推」与「幂等允许重来」是一件事的两半。
func TestProcessReleasesIdempotencyKeyWhenInsertFails(t *testing.T) {
	repo := &recordingRepo{insertErr: errors.New("boom: db down")}
	cryp, err := wxcrypto.New(testToken, testAESKey, testAppID)
	if err != nil {
		t.Fatalf("wxcrypto.New() error = %v", err)
	}
	p := callback.NewPipeline(callback.PipelineDeps{
		Crypto: cryp,
		Repo:   repo,
		MC:     cache.NewLocal(),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	p.Register("component_verify_ticket", &countingHandler{})

	in := buildIncoming(t, cryp, testAppID, ticketXML)
	ctx := context.Background()
	if _, err := p.Process(ctx, in); err == nil {
		t.Fatal("Process() error = nil, want 落库失败")
	}

	// 键被放掉了，所以「重推」这一次能真的走进管线（DB 恢复后就能落库）。
	repo.insertErr = nil
	res, err := p.Process(ctx, in)
	if err != nil {
		t.Fatalf("重推 Process() error = %v", err)
	}
	if res.Retriable {
		t.Fatal("重推仍 Retriable = true, want false")
	}
	if len(repo.events) != 1 {
		t.Fatalf("重推后落库 %d 条, want 1（键没放掉的话会被 SetNX 拦住，这里会是 0）", len(repo.events))
	}
}

// 处理器失败时同样要放掉键，否则微信重推进不来、ModeReclaimed 永远用不上。
func TestProcessReleasesIdempotencyKeyWhenHandlerFails(t *testing.T) {
	repo := &recordingRepo{}
	cryp, err := wxcrypto.New(testToken, testAESKey, testAppID)
	if err != nil {
		t.Fatalf("wxcrypto.New() error = %v", err)
	}
	p := callback.NewPipeline(callback.PipelineDeps{
		Crypto: cryp,
		Repo:   repo,
		MC:     cache.NewLocal(),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	h := &flakyHandler{}
	p.Register("component_verify_ticket", h)

	in := buildIncoming(t, cryp, testAppID, ticketXML)
	ctx := context.Background()
	if _, err := p.Process(ctx, in); err == nil {
		t.Fatal("首次 Process() error = nil, want handler 失败")
	}
	// 模拟微信重推：DB 那道走 ModeReclaimed（复用原行重跑），
	// 关键是 Redis 那道要放行 —— 键没放掉的话第二次连 handler 都进不去。
	repo.mode = callback.ModeReclaimed
	if _, err := p.Process(ctx, in); err != nil {
		t.Fatalf("重推 Process() error = %v", err)
	}
	if h.calls != 2 {
		t.Fatalf("handler 调用 = %d 次, want 2（第二次是重推真的重跑了一遍）", h.calls)
	}
}

// flakyHandler 第一次失败、之后成功，用来模拟一次瞬时故障。
type flakyHandler struct{ calls int }

func (h *flakyHandler) Handle(context.Context, *callback.Message) error {
	h.calls++
	if h.calls == 1 {
		return errHandlerBoom
	}
	return nil
}

func TestTenantSnapshotAtIngress(t *testing.T) {
	for _, tc := range []struct {
		source    int8
		lookupErr error
		want      bool
	}{
		{callback.SourceAuthorizer, nil, true}, {callback.SourceComponent, nil, false}, {callback.SourceAuthorizer, errors.New("lookup failed"), false},
	} {
		repo := &recordingRepo{}
		_, c := newPipeline(t, repo)
		calls := 0
		p := callback.NewPipeline(callback.PipelineDeps{Crypto: c, Repo: repo, MC: cache.NewLocal(), Logger: slog.Default(),
			TenantOf: func(context.Context, string) (*int64, error) { calls++; id := int64(19); return &id, tc.lookupErr },
		})
		in := authorizerIncoming(t, c, testAppID, textMsgXML)
		in.Source = tc.source
		_, err := p.Process(t.Context(), in)
		if err != nil || len(repo.events) != 1 {
			t.Fatalf("persisted %d events, err=%v", len(repo.events), err)
		}
		id := repo.events[0].TenantID
		if (id != nil) != tc.want || (id != nil && *id != 19) || (calls == 1) != (tc.source == callback.SourceAuthorizer) {
			t.Fatalf("source=%v err=%v tenant=%v calls=%v", tc.source, tc.lookupErr, id, calls)
		}
	}
}

func TestAuthorizerPathRejectsWrongNamespaceOrEmbeddedApp(t *testing.T) {
	for _, xml := range []string{
		strings.ReplaceAll(ticketXML, "component_verify_ticket", "unknown_component_type"),
		strings.ReplaceAll(textMsgXML, "</xml>", "<AuthorizerAppid>wxanother</AuthorizerAppid></xml>"),
	} {
		repo := &recordingRepo{}
		_, c := newPipeline(t, repo)
		lookups := 0
		p := callback.NewPipeline(callback.PipelineDeps{Crypto: c, Repo: repo, MC: cache.NewLocal(), Logger: slog.Default(),
			TenantOf: func(context.Context, string) (*int64, error) { lookups++; id := int64(1); return &id, nil }})
		fb := &replyingFallback{}
		p.SetAuthorizerFallback(fb)
		res, err := p.Process(t.Context(), authorizerIncoming(t, c, testAppID, xml))
		if err != nil || res.Retriable || len(repo.events) != 1 || repo.events[0].TenantID != nil || fb.calls != 0 || lookups != 0 || repo.markedStatus != callback.StatusSkipped {
			t.Errorf("lookups=%d forwards=%d status=%d err=%v", lookups, fb.calls, repo.markedStatus, err)
		}
	}
}

func TestOfficialReplyOrForward(t *testing.T) {
	for _, hit := range []bool{true, false} {
		repo := &recordingRepo{}
		_, c := newPipeline(t, repo)
		id := int64(27)
		p := callback.NewPipeline(callback.PipelineDeps{Crypto: c, Repo: repo, MC: cache.NewLocal(), Logger: slog.Default(), TenantOf: func(context.Context, string) (*int64, error) { return &id, nil }})
		fb := &replyingFallback{reply: []byte("<xml>downstream</xml>")}
		p.SetAuthorizerFallback(officialreply.Handler{Next: fb, Load: func(_ context.Context, tid int64, app, original string) (officialreply.Config, error) {
			if tid != 27 || app != "wxauthorizer00001" || original != "gh_abc" {
				t.Fatal("bad scope")
			}
			keyword := "你好"
			if !hit {
				keyword = "other"
			}
			return officialreply.Config{Enabled: true, Rules: []officialreply.Rule{{Enabled: true, Trigger: "exact", Keywords: []string{keyword}, Reply: officialreply.Reply{Type: "text", Content: "<你好&]]>"}}}}, nil
		}})
		in := authorizerIncoming(t, c, testAppID, textMsgXML)
		res, err := p.Process(t.Context(), in)
		if err != nil || res.Retriable || repo.markedStatus != callback.StatusSucceeded {
			t.Fatalf("result %v %v", res, err)
		}
		var env struct{ Encrypt string }
		if err := xml.Unmarshal(res.Reply, &env); err != nil {
			t.Fatal(err)
		}
		plain, _, err := c.Decrypt(env.Encrypt)
		if err != nil {
			t.Fatal(err)
		}
		if hit {
			var msg struct {
				ToUserName, FromUserName, Content, MsgType string
				CreateTime                                 int64
			}
			if xml.Unmarshal(plain, &msg) != nil || msg.ToUserName != "oUser001" || msg.FromUserName != "gh_abc" || msg.MsgType != "text" || msg.Content != "<你好&]]>" || msg.CreateTime == 0 || fb.calls != 0 {
				t.Fatalf("bad reply %s, forwarded %d", plain, fb.calls)
			}
		} else if fb.calls != 1 || string(plain) != string(fb.reply) {
			t.Fatalf("forwarding %d %s", fb.calls, plain)
		}
	}
}

func TestMenuClicksInSameSecond(t *testing.T) {
	repo := &recordingRepo{}
	_, c := newPipeline(t, repo)
	id := int64(27)
	p := callback.NewPipeline(callback.PipelineDeps{Crypto: c, Repo: repo, MC: cache.NewLocal(), Logger: slog.Default(), TenantOf: func(context.Context, string) (*int64, error) { return &id, nil }})
	fb := &replyingFallback{}
	p.SetAuthorizerFallback(officialreply.Handler{Next: fb, Load: func(context.Context, int64, string, string) (officialreply.Config, error) {
		return officialreply.Config{Enabled: true, Rules: []officialreply.Rule{{
			Enabled: true, Trigger: "click", Keywords: []string{"HELP"}, Reply: officialreply.Reply{Type: "text", Content: "帮助"},
		}}}, nil
	}})
	for i, key := range []string{"HELP", "OTHER", "HELP"} {
		msg := `<xml><FromUserName>user</FromUserName><ToUserName>gh</ToUserName><CreateTime>1731225600</CreateTime><MsgType>event</MsgType><Event>CLICK</Event><EventKey>` + key + `</EventKey></xml>`
		res, err := p.Process(t.Context(), authorizerIncoming(t, c, testAppID, msg))
		if err != nil || (len(res.Reply) > 0) != (i == 0) {
			t.Fatalf("%d: %v %v", i, res, err)
		}
	}
	if fb.calls != 1 || len(repo.events) != 2 {
		t.Fatalf("forwarded %d, events %d", fb.calls, len(repo.events))
	}
	old := *repo.events[0]
	old.IdempotencyKey = "wevt:CLICK:gh:user:1731225600"
	if err := p.ReplayEvent(t.Context(), &old, &id); err != nil || fb.lastDelivery.IdempotencyKey != old.IdempotencyKey {
		t.Fatalf("historical key changed: %+v %v", fb.lastDelivery, err)
	}
}

func TestFanCallbackLogs(t *testing.T) {
	var logs strings.Builder
	_, c := newPipeline(t, &recordingRepo{})
	repo := &recordingRepo{}
	p := callback.NewPipeline(callback.PipelineDeps{Crypto: c, Repo: repo, MC: cache.NewLocal(), Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	in := buildIncoming(t, c, testAppID, "<xml><MsgType>event</MsgType><Event>unsubscribe</Event><FromUserName>sample-openid</FromUserName><ToUserName>gh</ToUserName><CreateTime>1111</CreateTime></xml>")
	in.Source = callback.SourceAuthorizer
	in.AuthorizerAppID = "wx_test"
	for range 2 {
		_, _ = p.Process(t.Context(), in)
	}
	if len(repo.events) != 1 || strings.Contains(logs.String(), "sample-openid") {
		t.Fatal("duplicate delivery or personal data in callback logs")
	}
}
