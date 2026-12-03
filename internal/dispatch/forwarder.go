package dispatch

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/version"
)

// 转发请求头。集中成常量而不是散在拼装处：下游的接入说明照抄这一段，
// 改一个字母就是一次破坏性契约变更，放一起才看得见。
const (
	HeaderAppID          = "X-Wxc-Appid"
	HeaderEventID        = "X-Wxc-Event-Id"
	HeaderIdempotencyKey = "X-Wxc-Idempotency-Key"
	HeaderMsgType        = "X-Wxc-Msg-Type"
	HeaderEvent          = "X-Wxc-Event"
	HeaderDelivery       = "X-Wxc-Delivery"
	HeaderTimestamp      = "X-Wxc-Timestamp"
	HeaderNonce          = "X-Wxc-Nonce"
	HeaderSignature      = "X-Wxc-Signature"
)

// DefaultTimeout 是单次下推的整体超时（含连接与读体）。
//
// 微信只给 5 秒：解密+幂等+落库约 50ms，加密+签名+拼回包约 5ms，
// 3.5s 之后还留 ~1.4s 余量给 TLS 握手与 DB 抖动。调大它要同步缩减其它环节预算。
const DefaultTimeout = 3500 * time.Millisecond

// maxDownstreamBody 是读下游回包的上限，与 callback 的 maxCallbackBody 同值。
const maxDownstreamBody = 64 << 10

// errorBodyLimit 是失败时存进 process_error 的下游 body 截断长度。
//
// 截断而**不打全量**：下游的错误页可能带用户隐私，而 512 字符足够认出
// 「这是 Nginx 502 页」还是「这是业务的 JSON 报错」。
const errorBodyLimit = 512

// EndpointResolver 是 Forwarder 需要的全部配置读取能力。
//
// 刻意是窄接口而非整个 *Service：转发器只该拿到「这个 appid 往哪推、用什么签名」，
// 拿不到 Save / Delete / RotateSecret —— 数据面在类型层面就够不到管理面。
type EndpointResolver interface {
	ResolveDelivery(ctx context.Context, appID string, tenantID *int64) (*Endpoint, error)
}

// ForwarderDeps 是转发器依赖。
type ForwarderDeps struct {
	Endpoints EndpointResolver
	// Timeout 为零值时取 DefaultTimeout。
	Timeout time.Duration
	Logger  *slog.Logger
}

// Forwarder 把授权方消息同步转发给下游，并把下游的回复交回给管线。
// 它实现 callback.ReplyingHandler，装在管线的授权方兜底槽位上。
type Forwarder struct {
	endpoints    EndpointResolver
	client       *http.Client
	publicClient *http.Client
	logger       *slog.Logger
}

// NewForwarder 构造转发器。
//
// http.Client 的三处配置都不是默认值，各有理由：
//   - Timeout 是**整体**超时（含连接与读体），不是单纯的读超时 —— 微信的 5 秒是墙上时间
//   - MaxIdleConnsPerHost 抬到 32：每条回调一次 POST，默认的 2 会让连接反复重建，
//     TLS 握手直接吃掉超时预算
//   - CheckRedirect 禁止跟随：签名头会被原样带到重定向目标（可能是完全不同的主机），
//     且 POST 跟随 30x 的语义在各实现里本就不一致。3xx 按失败处理，管理员会在流水里看见
func NewForwarder(d ForwarderDeps) *Forwarder {
	timeout := d.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	newClient := func(dial func(context.Context, string, string) (net.Conn, error)) *http.Client {
		return &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				DialContext:         dial,
				MaxIdleConnsPerHost: 32,
				IdleConnTimeout:     90 * time.Second,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	dialer := &net.Dialer{Control: checkPublicSocket}
	return &Forwarder{
		endpoints:    d.Endpoints,
		logger:       d.Logger,
		client:       newClient(nil),
		publicClient: newClient(dialer.DialContext),
	}
}

// HandleWithReply 转发一条报文并返回下游给的被动回复明文（可能为空）。
//
// 返回 callback.SkipError 的三种情形都满足「重推多少次结果都一样」：
// 缺 appid、未配置地址、已停用。其余错误一律让管线标失败并让微信重推。
//
// **不做本地重试** —— 重推就是重试，再叠一层会把 5 秒预算吃光，
// 还让「到底试了几次」说不清。
func (f *Forwarder) HandleWithReply(
	ctx context.Context, m *callback.Message, d callback.Delivery,
) ([]byte, error) {
	appID := m.AuthorizerAppid
	if appID == "" {
		// 只可能来自「路由没带 :appid」这类配置问题，重推救不回来。
		return nil, callback.Skip("授权方 appid 缺失，无法确定下推地址")
	}

	ep, err := f.endpoints.ResolveDelivery(ctx, appID, d.TenantID)
	switch {
	case errors.Is(err, ErrNoEndpoint):
		// 地址不会在微信 20 秒的重推窗口里被人配上。补救是 status=3 让管理端筛得出来，
		// 配好之后用回放补投。
		return nil, callback.Skip("授权方 %s 未配置事件下推地址", appID)
	case errors.Is(err, ErrDisabled):
		return nil, callback.Skip("授权方 %s 的事件下推已停用", appID)
	case err != nil:
		return nil, err
	}

	started := time.Now()
	reply, err := f.post(ctx, ep, m, d)
	elapsed := time.Since(started)
	if err != nil {
		// URL **可以**进日志（管理员配的，不是凭据）；密钥与签名绝不进。
		f.logger.Error("dispatch: 转发下游失败",
			"authorizer_appid", appID, "event_id", d.EventID, "delivery", string(d.Attempt),
			"url", ep.URL, "elapsed", elapsed, "err", err)
		return nil, err
	}
	f.logger.Debug("dispatch: 转发下游成功",
		"authorizer_appid", appID, "event_id", d.EventID, "delivery", string(d.Attempt),
		"elapsed", elapsed, "has_reply", len(reply) > 0)
	return reply, nil
}

// post 打一次下游并把回包翻成「回复明文 / 失败」。
func (f *Forwarder) post(
	ctx context.Context, ep *Endpoint, m *callback.Message, d callback.Delivery,
) ([]byte, error) {
	// [重要] Body 是解密后的**明文 XML 原文**（Message.Raw），逐字节原样。
	// 不重新序列化 —— 那会丢掉 Message 结构体没声明的字段，
	// 而业务消息的字段集是开放的（微信随时会加）。
	body := m.Raw

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep.URL, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("dispatch: 构造下游请求: %w", err)
	}

	nonce, err := newNonce()
	if err != nil {
		return nil, err
	}
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)

	req.Header.Set("Content-Type", "application/xml; charset=utf-8")
	req.Header.Set("User-Agent", "wx-component-pro/"+version.Version)
	req.Header.Set(HeaderAppID, ep.AuthorizerAppID)
	req.Header.Set(HeaderEventID, strconv.FormatInt(d.EventID, 10))
	req.Header.Set(HeaderIdempotencyKey, d.IdempotencyKey)
	req.Header.Set(HeaderMsgType, m.MsgType)
	// Event 只在 MsgType=event 时出现，让下游免解 XML 即可路由。
	if m.MsgType == "event" && m.Event != "" {
		req.Header.Set(HeaderEvent, m.Event)
	}
	req.Header.Set(HeaderDelivery, string(d.Attempt))
	req.Header.Set(HeaderTimestamp, timestamp)
	req.Header.Set(HeaderNonce, nonce)
	req.Header.Set(HeaderSignature, Sign(ep.Secret, timestamp, nonce, body))

	client := f.client
	if ep.PublicOnly {
		client = f.publicClient
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("dispatch: 请求下游失败: %w", err)
	}
	defer res.Body.Close() //nolint:errcheck // 响应体只读，关闭失败无后果

	raw, err := io.ReadAll(io.LimitReader(res.Body, maxDownstreamBody))
	if err != nil {
		return nil, fmt.Errorf("dispatch: 读下游回包失败（HTTP %d）: %w", res.StatusCode, err)
	}
	return interpret(res.StatusCode, raw)
}

// interpret 按契约（设计 §7.3）解读下游回包。
//
// [重要] 只认两种形状（空/success、以 <xml 开头），**其余一律算失败**。
// 这一条是刻意的：下游挂掉时反代常返回 HTTP 200 的错误页或 JSON，宽容解析会把它
// 当成「处理成功、无需回复」，于是消息静默消失、流水显示绿色 —— 这是最坏的失败模式。
func interpret(status int, raw []byte) ([]byte, error) {
	trimmed := bytes.TrimSpace(raw)

	// 非 2xx（含 3xx —— 我们禁止跟随重定向）一律失败。
	if status < 200 || status > 299 {
		return nil, fmt.Errorf("dispatch: 下游返回 HTTP %d: %s",
			status, truncate(string(trimmed), errorBodyLimit))
	}
	if len(trimmed) == 0 || strings.EqualFold(string(trimmed), "success") {
		return nil, nil
	}
	if bytes.HasPrefix(trimmed, []byte("<xml")) {
		return trimmed, nil
	}
	return nil, fmt.Errorf("dispatch: 下游回包既不是 success 也不是 XML: %s",
		truncate(string(trimmed), errorBodyLimit))
}

// truncate 按 rune 截断。按字节切会在多字节字符中间断开，
// 产生非法 UTF-8 会被严格模式的 MySQL 拒收（process_error 要存这段）。
func truncate(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "…"
}

// nonceBytes 是 X-Wxc-Nonce 的随机字节数（hex 后 16 字符）。
const nonceBytes = 8

func newNonce() (string, error) {
	buf := make([]byte, nonceBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("dispatch: 生成 nonce: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// Sign 计算 X-Wxc-Signature：
//
//	signingString = timestamp + "\n" + nonce + "\n" + hex(SHA256(body))
//	signature     = hex(HMAC_SHA256(secret, signingString))
//
// **body 进签名的是摘要而非原文**，下游可以先验完头再决定要不要读体。
//
// 下游侧校验（写进接入说明）：常数时间比较 + |now - timestamp| ≤ 300s。
// 防重放由下游配合 X-Wxc-Idempotency-Key 去重完成 —— 本服务不做 nonce 存储，
// 那属于下游的状态。
//
// 导出它是为了让接入方与文档有一个可引用的权威实现；本包的单测**不复用**它，
// 而是另写一份独立的验签函数比对，否则测试只能证明"代码等于自己"。
func Sign(secret, timestamp, nonce string, body []byte) string {
	sum := sha256.Sum256(body)
	mac := hmac.New(sha256.New, []byte(secret))
	// hash.Hash 的 Write 文档保证永不返回错误，故不检查。
	mac.Write([]byte(timestamp + "\n" + nonce + "\n" + hex.EncodeToString(sum[:])))
	return hex.EncodeToString(mac.Sum(nil))
}
