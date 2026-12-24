package callback

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxcrypto"
)

// 已知的 InfoType（服务商全局回调）。
const (
	InfoTypeComponentVerifyTicket = "component_verify_ticket"
	InfoTypeAuthorized            = "authorized"
	InfoTypeUpdateAuthorized      = "updateauthorized"
	InfoTypeUnauthorized          = "unauthorized"
)

// 已知的 Event（授权方回调，MsgType=event）。
//
// [重要] 代码审核结果是**推送**不是轮询：收到即更新 mp_version，
// 不需要定时打微信查审核状态（设计 §8）。
const (
	EventWeappAuditSuccess = "weapp_audit_success"
	EventWeappAuditFail    = "weapp_audit_fail"
	EventWeappAuditDelay   = "weapp_audit_delay"
)

// 本服务自己生成的授权方事件（不是微信推送），经 Emit 落流水并下推。
//
// 微信在提交审核、撤回审核时都不发事件，下游又需要知道「审核开始了 / 撤回了」，
// 所以由 mpdev 在调微信成功后补发。前缀 wxc_ 与微信的事件名空间隔开。
// 改名是对下游的破坏性契约变更。
const (
	EventWxcAuditSubmit   = "wxc_audit_submit"
	EventWxcAuditWithdraw = "wxc_audit_withdraw"
)

// idempotencyTTL 是 Redis 幂等键的存活时间。
// 微信重推窗口远小于此，DB 唯一键则是永久兜底。
const idempotencyTTL = 5 * time.Minute

// idempotencyKeyPrefix 是 Redis 幂等键的前缀。失败路径要按同一规则删键，
// 拼串散在两处早晚会差一个字符，那种 bug 表现成「重推白烧一次」，极难发现。
const idempotencyKeyPrefix = "wxcp:cbidem:"

// persistTimeout 是落库与状态更新的超时上限，见 persistCtx。
const persistTimeout = 2 * time.Second

// persistCtx 剥掉调用方的取消信号，另给一个短超时。
//
// [重要] 落库与状态更新一律走它。Process 拿的是 c.Request.Context()，微信在 5 秒时
// 断连会取消它；若 MarkProcessed 跟着被取消，「微信把我们等超时了」这件事连一条流水
// 都留不下 —— 行永远停在 received，而这恰恰是最需要排障的那一类失败。
// 转发本身**不用**它（微信都不要了，继续打下游没意义）。
// 与 bootstrap.Components 剥离取消信号是同一个套路。
func persistCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), persistTimeout)
}

// Handler 处理一类回调。返回错误会让流水标失败，并让微信重推（见 Result.Retriable）。
type Handler interface {
	Handle(ctx context.Context, m *Message) error
}

// ReplyingHandler 是能产生**被动回复**的处理器。
//
// officialreply.Handler 匹配本地规则，未命中交给 dispatch.Forwarder。
// 它挂在管线的兜底槽位上，见 SetAuthorizerFallback。
//
// 返回的 replyXML 是**明文** XML，加密封装由管线做 —— timestamp / nonce 在 Incoming 里、
// *wxcrypto.Crypto 在管线里，处理器两样都没有。
type ReplyingHandler interface {
	HandleWithReply(ctx context.Context, m *Message, d Delivery) (replyXML []byte, err error)
}

// SkipError 是处理器用来说「我明确决定不处理这条报文」的错误。
//
// 它与普通错误的区别只有一条，但很要紧：**重推多少次结果都一样**。
// 所以管线把它标成 StatusSkipped 并照常回 success，而不是回空 body 让微信重推三次、
// 换来一条用户可见的「该公众号提供的服务出现故障」。
//
// Reason 会**原样**进 process_error —— 这一格此时存的不是错误，是**决策理由**。
// 没有它，status=3 会变成「反正不处理」的垃圾桶，排障时看不出是漏配了还是本来就不该处理。
type SkipError struct{ Reason string }

func (e *SkipError) Error() string { return e.Reason }

// Skip 构造一个 SkipError。
func Skip(format string, args ...any) error {
	return &SkipError{Reason: fmt.Sprintf(format, args...)}
}

// EventStore 是管线需要的落库能力，便于测试替换。
type EventStore interface {
	InsertOrReclaim(ctx context.Context, e *Event) (InsertMode, error)
	MarkProcessed(ctx context.Context, id int64, status int8, processErr string) error
}

// Incoming 是一次原始投递。
type Incoming struct {
	Source          int8
	AuthorizerAppID string
	Signature       string
	Timestamp       string
	Nonce           string
	Body            []byte
}

// Result 是一次 Process 的结论，决定 HTTP 层给微信写什么。
//
// [重要] Retriable 放在这里而不是用哨兵错误让 gin handler 去判：管线是唯一知道
// 「报文识别到哪一步」的地方，让它直接给结论。用 errors.Is 在 handler 里判，
// 等于把这个判断散到两个包，两边迟早对不上。
type Result struct {
	// Reply 是已加密封装、可直接写出的回包 XML。
	Reply []byte
	// Retriable 表示该失败值得微信重推（HTTP 层写空 body）。
	Retriable bool
	// EmptyAck 是公众号全网发布检测要求的正常空响应，不代表失败。
	EmptyAck      bool
	afterResponse func()
}

// PipelineDeps 是管线依赖。
type PipelineDeps struct {
	ReplyReleaseCheck func(ctx context.Context, appID, openID, code string) error
	TenantOf          func(context.Context, string) (*int64, error)
	Crypto            *wxcrypto.Crypto
	Repo              EventStore
	MC                cache.Cache
	Logger            *slog.Logger
}

// Pipeline 串起验签 → 解密 → AppId 校验 → 幂等 → 落库 → 路由。
type Pipeline struct {
	replyReleaseCheck func(ctx context.Context, appID, openID, code string) error
	tenantOf          func(context.Context, string) (*int64, error)
	crypto            *wxcrypto.Crypto
	repo              EventStore
	mc                cache.Cache
	logger            *slog.Logger
	handlers          map[string]Handler

	// forwardAfter 标记哪些已注册的路由在本地处理之后**还要**交给兜底转发器下推。
	// 见 RegisterEventAndForward。
	forwardAfter map[string]bool

	// authorizerFallback 接住**授权方**回调里没有注册处理器的报文。
	// 单独一个字段、单独一个类型，见 SetAuthorizerFallback。
	authorizerFallback ReplyingHandler
}

// NewPipeline 构造管线。
func NewPipeline(d PipelineDeps) *Pipeline {
	return &Pipeline{
		replyReleaseCheck: d.ReplyReleaseCheck,
		tenantOf:          d.TenantOf,
		crypto:            d.Crypto,
		repo:              d.Repo,
		mc:                d.MC,
		logger:            d.Logger,
		handlers:          make(map[string]Handler),
		forwardAfter:      make(map[string]bool),
	}
}

// Register 注册某个 InfoType 的处理器（服务商全局回调）。
func (p *Pipeline) Register(infoType string, h Handler) {
	p.handlers[infoType] = h
}

// RegisterEvent 注册某个 Event 的处理器（授权方回调，MsgType=event）。
//
// 与 Register 共用同一张表，键加了 event: 前缀，两个命名空间不会撞车。
func (p *Pipeline) RegisterEvent(event string, h Handler) {
	p.handlers[eventKeyPrefix+event] = h
}

// RegisterEventAndForward 注册某个 Event 的本地处理器，并要求本地处理之后
// 再把同一条报文交给兜底转发器，按该授权方的事件下推配置投给下游。
//
// 用于代码审核结果：本服务要更新 mp_version，下游也要据此开关业务入口。
// 两步**都执行**，任一步失败就标 failed 并让微信重推（见 handleAndForward），
// 所以 h 必须对同一条报文幂等 —— 重推和回放都会让它再跑一遍。
// 只对授权方回调生效；没有装兜底转发器时等同 RegisterEvent。
func (p *Pipeline) RegisterEventAndForward(event string, h Handler) {
	p.RegisterEvent(event, h)
	p.forwardAfter[eventKeyPrefix+event] = true
}

// SetAuthorizerFallback 装上兜底处理器：授权方回调里没有注册处理器的报文交给它。
//
// [重要] 名字里带 Authorizer 是因为它**只对 SourceAuthorizer 生效** ——
// 服务商全局的未知 InfoType 不该被投给某个授权方的下游。
//
// 只有兜底槽位需要回包能力，Register 和 RegisterEvent 仍收 Handler。
func (p *Pipeline) SetAuthorizerFallback(h ReplyingHandler) {
	p.authorizerFallback = h
}

// Process 处理一次投递。
//
// 全网发布检测的正常空响应与失败重推分开。其余回调按原规则返回
// success、加密被动回复或失败空响应。
// 返回的 error 只用于日志；HTTP 层看的是 Result。
func (p *Pipeline) Process(ctx context.Context, in Incoming) (Result, error) {
	env, err := parseEnvelope(in.Body)
	if err != nil {
		return Result{}, err
	}

	// 先验签再解密：顺序不能颠倒，否则等于拿未经验证的数据做密码学运算。
	if !wxcrypto.VerifySignature(p.crypto.Token(), in.Timestamp, in.Nonce, env.Encrypt, in.Signature) {
		return Result{}, fmt.Errorf("callback: 签名校验失败")
	}

	plain, msgAppID, err := p.crypto.Decrypt(env.Encrypt)
	if err != nil {
		return Result{}, err
	}

	// 解出的 AppId 与本服务配置的服务商 appid 不一致：直接忽略，防串数据。
	if msgAppID != p.crypto.AppID() {
		p.logger.Warn("callback: 忽略非本服务商的报文",
			"msg_appid", msgAppID, "self_appid", p.crypto.AppID())
		return Result{}, nil
	}

	m, err := parseMessage(plain)
	if err != nil {
		return Result{}, err
	}

	// [重要] 授权方回调的报文里**没有** AuthorizerAppid：那个 appid 只存在于
	// URL 路径上（微信按 $APPID$ 占位符替换）。代码审核结果处理器与下推转发器都要靠它
	// 才知道该操作哪个账号，所以在这里补进报文，让 handler 只依赖 *Message。
	// 服务商全局回调走的路由不带 :appid，in.AuthorizerAppID 为空，这里是空操作。
	if m.AuthorizerAppid == "" && in.AuthorizerAppID != "" {
		m.AuthorizerAppid = in.AuthorizerAppID
	}

	check := detectReleaseCheck(m, in.Source, in.AuthorizerAppID)
	key := m.idempotencyKey()
	fresh, err := p.mc.SetNX(ctx, idempotencyKeyPrefix+key, "1", idempotencyTTL)
	switch {
	case err != nil:
		// 两道幂等的价值就在于任一道挂了另一道还在：下面的 InsertOrReclaim 唯一键兜底
		// 正是为「Redis 丢键/不可用」准备的。这里若直接 return，反而会在 DB 兜底
		// 生效之前就把整条投递丢弃——对微信仍回 success 不重推，事件永久丢失。
		// 因此不 return：按 fresh（不跳过）处理，把判重完全交给下面的 DB 唯一键。
		p.logger.Warn("callback: 幂等判定写 Redis 失败，降级到 DB 唯一键兜底",
			"err", err, "idempotency_key", logKey(key))
	case !fresh:
		// 这道键现在多一个职责：**挡住并发重推**（微信约 5s 一次，上一次可能还在飞）。
		p.logger.Info("callback: 重复投递已跳过", "idempotency_key", logKey(key))
		return Result{EmptyAck: check.emptyAck}, nil
	}

	payload, err := m.payloadJSON()
	if err != nil {
		return Result{}, err
	}

	event := &Event{
		Source:          in.Source,
		AuthorizerAppID: in.AuthorizerAppID,
		InfoType:        m.InfoType,
		MsgType:         m.MsgType,
		IdempotencyKey:  key,
		RawEncrypted:    env.Encrypt,
		Payload:         payload,
		ProcessStatus:   StatusReceived,
		ReceivedAt:      time.Now(),
	}

	// The callback signature authenticates the message, not the HTTP path. A
	// component event or conflicting embedded appid cannot be attributed to this tenant.
	authorizerMessage := in.Source == SourceAuthorizer && in.AuthorizerAppID != "" && m.InfoType == "" && m.AuthorizerAppid == in.AuthorizerAppID
	if authorizerMessage && !check.dedicated && p.tenantOf != nil {
		id, err := p.tenantOf(ctx, in.AuthorizerAppID)
		if err != nil {
			p.logger.Warn("callback: 获取租户快照失败", "appid", in.AuthorizerAppID, "err", err)
		} else {
			event.TenantID = id
		}
	}
	insertCtx, cancelInsert := persistCtx(ctx)
	mode, err := p.repo.InsertOrReclaim(insertCtx, event)
	cancelInsert()
	if err != nil {
		// 落库本身失败（DB 抖动）是唯一值得重推的非处理器错误：
		// 什么都没存下来，重推是把这条事件救回来的唯一机会。
		//
		// [重要] 必须**同时**放掉幂等键。「回空 body 让微信重推」与「幂等允许重来」
		// 是一件事的两半：只回空 body 而键还在，5 秒后的重推会被 SetNX 直接拦住
		// （TTL 5 分钟 > 微信 20 秒窗口），那次重推白烧、事件照样丢。
		// 这里不存在 markFailure 那条顺序约束 —— 根本没有行可标。
		p.releaseIdempotency(ctx, key)
		return Result{Retriable: true}, err
	}
	switch mode {
	case ModeSkip:
		p.logger.Info("callback: 幂等兜底命中，跳过", "idempotency_key", logKey(key))
		return Result{EmptyAck: check.emptyAck}, nil
	case ModeReclaimed:
		// 明确记下来，否则日志里看不出为什么同一条消息出现两次。
		p.logger.Info("callback: 微信重推触发重试，复用原流水行",
			"event_id", event.ID, "idempotency_key", logKey(key), "info_type", m.InfoType)
	case ModeFresh:
		// 落库成功即「收到一条新投递」，配合已有的验签失败/幂等命中日志，
		// 三者凑齐才能在日志层面完整看出「收到数/验签失败数/幂等命中数」。
		p.logger.Debug("callback: 事件已落库", "info_type", m.InfoType, "idempotency_key", logKey(key))
	}

	d := Delivery{
		TenantID:       event.TenantID,
		EventID:        event.ID,
		IdempotencyKey: key,
		Attempt:        attemptOf(mode),
	}

	if check.dedicated {
		return p.handleReleaseCheck(ctx, in, m, d, check)
	}

	route := m.routingKey()
	h, ok := p.handlers[route]
	if !ok {
		if !authorizerMessage || p.authorizerFallback == nil {
			p.logger.Warn("callback: 未注册的回调类型，已落库未处理",
				"routing_key", route, "info_type", m.InfoType, "msg_type", m.MsgType, "event", m.Event)
			p.markSkipped(ctx, d.EventID, "未注册的回调类型: "+route)
			return Result{}, nil
		}

		return p.fallback(ctx, in, m, d, route)
	}

	if p.forwardAfter[route] && authorizerMessage && p.authorizerFallback != nil {
		skipReason, err := p.handleAndForward(ctx, m, d, h)
		if err != nil {
			return p.markFailure(ctx, d, route, err)
		}
		if skipReason != "" {
			p.markSkipped(ctx, d.EventID, skipReason)
			return Result{}, nil
		}
		p.markSucceeded(ctx, d.EventID)
		return Result{}, nil
	}

	if err := h.Handle(ctx, m); err != nil {
		return p.markFailure(ctx, d, route, err)
	}
	p.markSucceeded(ctx, d.EventID)
	return Result{}, nil
}

// attemptOf 把落库结局翻成投递语义。ModeSkip 到不了这里（上面已 return）。
func attemptOf(mode InsertMode) Attempt {
	if mode == ModeReclaimed {
		return AttemptRetry
	}
	return AttemptInitial
}

// handleAndForward 先交本地处理器，再交兜底转发器下推。h 为 nil 时只下推。
//
// [重要] 本地失败也照样下推：本地失败多半是本服务自己的库抖动，下游与它无关，
// 没必要陪着晚收。两步的结论合并成一个：
//
//	任一步返回普通错误 → 返回错误（调用方标 failed、让微信重推、可回放）
//	本地成功、下推被跳过（未配地址 / 已停用）→ 返回 skipReason（调用方标 skipped）
//	两步都成功 → 两个返回值都为零
//
// 重推与回放会让两步都再跑一遍：本地处理器必须幂等，下游按 X-Wxc-Idempotency-Key
// 或报文摘要去重。下游的被动回复被丢弃：这类事件微信不读回包。
func (p *Pipeline) handleAndForward(
	ctx context.Context, m *Message, d Delivery, h Handler,
) (skipReason string, err error) {
	var localErr error
	if h != nil {
		localErr = h.Handle(ctx, m)
	}
	_, fwdErr := p.authorizerFallback.HandleWithReply(ctx, m, d)

	// 只有 localErr 用 %w 包进去：SkipError 若被包进失败错误，markFailure 的
	// errors.As 会把整条判成 skipped。
	var skip *SkipError
	fwdSkipped := errors.As(fwdErr, &skip)
	switch {
	case localErr != nil && fwdErr == nil:
		return "", fmt.Errorf("本地处理失败（已下推）: %w", localErr)
	case localErr != nil && fwdSkipped:
		return "", fmt.Errorf("本地处理失败（未下推：%s）: %w", skip.Reason, localErr)
	case localErr != nil:
		return "", fmt.Errorf("本地处理失败: %w；下推失败: %s", localErr, fwdErr.Error())
	case fwdSkipped:
		if h == nil {
			return skip.Reason, nil
		}
		return "本地已处理；" + skip.Reason, nil
	case fwdErr != nil:
		if h == nil {
			return "", fwdErr
		}
		return "", fmt.Errorf("本地已处理；下推失败: %w", fwdErr)
	}
	return "", nil
}

// fallback 处理「没有注册处理器」的报文。
//
// 只有**授权方**回调才落到兜底转发器；服务商全局的未知 InfoType 一律标 skipped ——
// 它们没有「归属某个授权方的接收地址」这个语义，且本服务是它们唯一的消费方。
func (p *Pipeline) fallback(
	ctx context.Context, in Incoming, m *Message, d Delivery, route string,
) (Result, error) {

	replyXML, err := p.authorizerFallback.HandleWithReply(ctx, m, d)
	if err != nil {
		return p.markFailure(ctx, d, route, err)
	}
	if len(replyXML) == 0 {
		p.markSucceeded(ctx, d.EventID)
		return Result{}, nil
	}

	reply, err := p.sealReply(replyXML, in.Timestamp, in.Nonce)
	if err != nil {
		// 处理器已经成功了（下游收到并回了内容），只是我们封不出回包。
		// 按上面那条唯一规则这**不是**「处理器返回错误」，所以不重推：
		// 重推只会把同一条消息再投一次给下游，换不来不同结果。
		// 标失败 + 记 Error 是为了让这条几乎不可能发生的路径不至于无声无息。
		p.logger.Error("callback: 封装被动回复失败", "event_id", d.EventID, "err", err)
		p.markProcessed(ctx, d.EventID, StatusFailed, err.Error())
		return Result{}, err
	}
	p.markSucceeded(ctx, d.EventID)
	return Result{Reply: reply}, nil
}

// markFailure 收口处理器失败的三步。
//
// [重要] 顺序不可颠倒：**先标库，再删缓存键**。
// 反过来会留下一个窗口：重推在这中间到达，SetNX 放行（键没了），回查却看到行还是
// received → ModeSkip，白白烧掉一次重推机会。按这个顺序，**任何观察到 Redis 键消失的
// 重推，必然也观察到 DB 行是 failed**。
// （与 token.Refresher.ForceRefresh 的「先清库再删缓存」是同一条论证：
// 让两个存储的可见性顺序单向收敛。）
func (p *Pipeline) markFailure(ctx context.Context, d Delivery, route string, err error) (Result, error) {
	// 处理器明确说「不该处理」：那不是失败，重推也没用。
	var skip *SkipError
	if errors.As(err, &skip) {
		p.logger.Info("callback: 已决定不处理", "routing_key", route,
			"event_id", d.EventID, "reason", skip.Reason)
		p.markSkipped(ctx, d.EventID, skip.Reason)
		return Result{}, nil
	}

	p.markProcessed(ctx, d.EventID, StatusFailed, err.Error())
	p.releaseIdempotency(ctx, d.IdempotencyKey)
	return Result{Retriable: true}, fmt.Errorf("callback: 处理 %s: %w", route, err)
}

// 事件幂等键含 OpenID，保留历史去重和下推契约，日志只记事件类型。
func logKey(key string) string {
	if strings.HasPrefix(key, "wevt:") || strings.HasPrefix(key, "evt:") {
		parts := strings.SplitN(key, ":", 3)
		return parts[0] + ":" + parts[1]
	}
	return key
}

// releaseIdempotency 放掉 Redis 幂等键，让微信的重推能真的走进管线。
//
// 只记 Warn，调用方仍返 Retriable。代价是这轮重推会全部卡在 SetNX
// （TTL 5 分钟 > 微信 20 秒窗口）—— 本次重推机会作废，靠管理端回放补。
// **不为此加重试**：Redis 挂了的时候 SetNX 本来就已降级放行，两条降级路径互补。
func (p *Pipeline) releaseIdempotency(ctx context.Context, key string) {
	delCtx, cancel := persistCtx(ctx)
	defer cancel()
	if err := p.mc.Del(delCtx, idempotencyKeyPrefix+key); err != nil {
		p.logger.Warn("callback: 删幂等键失败，本轮重推将被 SetNX 拦住，需走管理端回放",
			"err", err, "idempotency_key", logKey(key))
	}
}

func (p *Pipeline) markSucceeded(ctx context.Context, id int64) {
	p.markProcessed(ctx, id, StatusSucceeded, "")
}

func (p *Pipeline) markSkipped(ctx context.Context, id int64, reason string) {
	p.markProcessed(ctx, id, StatusSkipped, reason)
}

func (p *Pipeline) markProcessed(ctx context.Context, id int64, status int8, detail string) {
	markCtx, cancel := persistCtx(ctx)
	defer cancel()
	if err := p.repo.MarkProcessed(markCtx, id, status, detail); err != nil {
		p.logger.Error("callback: 标记处理状态出错", "event_id", id, "status", status, "err", err)
	}
}

// cdata 让一个字符串以 <![CDATA[...]]> 的形式落进它所属的元素。
//
// 必须套一层结构体：encoding/xml 的 ",cdata" 描述的是「本元素的字符数据」，
// 不能与元素名写在同一个 tag 里（`xml:"Encrypt,cdata"` 会被判为非法 tag）。
type cdata struct {
	Value string `xml:",cdata"`
}

// replyEnvelope 是给微信的被动回复信封。
//
// 用 encoding/xml 而非手拼字符串：nonce 来自请求参数，手拼 CDATA 时
// 一个 "]]>" 就能把回包结构破开。Marshal 会把它拆成多段 CDATA，转义责任在库里。
//
// TimeStamp 刻意不加 CDATA：它是数字，微信自己的示例也不包。
type replyEnvelope struct {
	XMLName      xml.Name `xml:"xml"`
	Encrypt      cdata    `xml:"Encrypt"`
	MsgSignature cdata    `xml:"MsgSignature"`
	TimeStamp    string   `xml:"TimeStamp"`
	Nonce        cdata    `xml:"Nonce"`
}

// sealReply 把明文回复加密封装成可直接写给微信的回包。
//
// [重要] 加密回包由管线做而不是 gin handler：timestamp / nonce 在 Incoming 里、
// *wxcrypto.Crypto 在管线里，handler 两样都没有。
//
// 回包用**请求里的** timestamp / nonce；密文里的 appid 是**服务商 appid** ——
// 第三方平台代收代回，两端都用服务商身份。
func (p *Pipeline) sealReply(plainXML []byte, timestamp, nonce string) ([]byte, error) {
	encrypted, err := p.crypto.Encrypt(plainXML, p.crypto.AppID())
	if err != nil {
		return nil, fmt.Errorf("callback: 加密被动回复: %w", err)
	}
	out, err := xml.Marshal(replyEnvelope{
		Encrypt:      cdata{Value: encrypted},
		MsgSignature: cdata{Value: wxcrypto.Sign(p.crypto.Token(), timestamp, nonce, encrypted)},
		TimeStamp:    timestamp,
		Nonce:        cdata{Value: nonce},
	})
	if err != nil {
		return nil, fmt.Errorf("callback: 序列化被动回复: %w", err)
	}
	return out, nil
}

// ErrNoHandler 表示该回调类型没有注册处理器，无法重放。
var ErrNoHandler = errors.New("callback: 该回调类型未注册处理器")

var ErrReleaseCheckReplay = errors.New("全网发布专用号不支持重放，请在微信重新发起检测")

// ErrTenantLocalReplay prevents a historical local callback from updating current authorizer state.
var ErrTenantLocalReplay = errors.New("callback: 租户无法重放本地处理的回调")

// Replay 重放一条已落库的回调。
//
// [重要] 它与 Process 的差别是刻意的，三处都不做：
//   - 不验签：callback_event 只存了密文，没存 timestamp/nonce/msg_signature
//     （建表时的取舍），四元签名根本重算不出来。重放是管理员在已鉴权的管理端
//     手动触发的，来源可信，不需要再证明报文来自微信。
//   - 不查幂等：重放的全部意义就是「再执行一次」，撞幂等等于什么也没做。
//   - 不落流水：这次重放不是一次新的投递，再插一行会把「收到几次推送」这个
//     指标搞脏。处理结果由调用方更新原来那一行的 process_status。
//
// 仍然保留的是解密与 AppId 校验：库里可能留着换服务商 appid 之前的历史流水，
// 拿它们去调微信会打到别人的账号上。
//
// 注意 authorized / updateauthorized 这两类重放大概率会失败——它们携带的
// authorization_code 只有约 10 分钟有效期。**下推的业务消息没有这个问题**，
// 回放对它特别有用：微信已直推一段时间，库里攒着一批落进「未注册」分支的业务消息，
// 下推配好之后这批可以直接回放补投给下游。
//
// authorizerAppID 来自流水行的同名列（原始 URL 路径上的 appid）：
// 授权方事件的报文体里根本没有它，不带进来的话代码审核类回调与下推都重放不出结果。
// source 与 eventID 同样取自流水行 —— 前者决定要不要走兜底转发器，
// 后者拼进 Delivery 交给下游做去重。服务商全局回调传 SourceComponent 与空 appid 即可。
func (p *Pipeline) Replay(
	ctx context.Context, rawEncrypted, authorizerAppID string, source int8, eventID int64,
) error {
	return p.ReplayEvent(ctx, &Event{ID: eventID, Source: source, RawEncrypted: rawEncrypted, AuthorizerAppID: authorizerAppID}, nil)
}

func (p *Pipeline) ReplayEvent(ctx context.Context, e *Event, tenantID *int64) error {
	plain, msgAppID, err := p.crypto.Decrypt(e.RawEncrypted)
	if err != nil {
		return fmt.Errorf("callback.Replay 解密: %w", err)
	}
	if msgAppID != p.crypto.AppID() {
		return fmt.Errorf("callback.Replay: 报文 AppId %q 与本服务商 %q 不一致",
			msgAppID, p.crypto.AppID())
	}

	m, err := parseMessage(plain)
	if err != nil {
		return fmt.Errorf("callback.Replay 解析: %w", err)
	}
	if m.AuthorizerAppid == "" && e.AuthorizerAppID != "" {
		m.AuthorizerAppid = e.AuthorizerAppID
	}

	if detectReleaseCheck(m, e.Source, e.AuthorizerAppID).dedicated {
		return ErrReleaseCheckReplay
	}

	// 优先沿用历史流水键，避免 CLICK、SCAN 的新算法改变下游去重结果。
	key := e.IdempotencyKey
	if key == "" {
		key = m.idempotencyKey()
	}
	d := Delivery{
		TenantID:       tenantID,
		EventID:        e.ID,
		IdempotencyKey: key,
		Attempt:        AttemptReplay,
	}

	route := m.routingKey()
	h, ok := p.handlers[route]
	if !ok {
		if e.Source != SourceAuthorizer || p.authorizerFallback == nil {
			return fmt.Errorf("callback.Replay(%s): %w", route, ErrNoHandler)
		}
		// [重要] 回包在这里被**显式丢弃**：一条迟到几小时的被动回复没有任何地方
		// 可以送。让它走一个「碰巧不返回回包」的方法反而更脆 —— 读代码的人看不出
		// 回包去哪了，改的人也不知道不能加回去。
		// 转发头带 X-Wxc-Delivery: replay，下游可据此决定是否改走客服消息接口补发。
		if _, err := p.authorizerFallback.HandleWithReply(ctx, m, d); err != nil {
			return fmt.Errorf("callback.Replay 转发 %s: %w", route, err)
		}
		return nil
	}
	if p.forwardAfter[route] && e.Source == SourceAuthorizer && p.authorizerFallback != nil {
		// 租户回放不能改本地状态（理由同下方 ErrTenantLocalReplay），只补投下游。
		local := h
		if tenantID != nil {
			local = nil
		}
		skipReason, err := p.handleAndForward(ctx, m, d, local)
		if err != nil {
			return fmt.Errorf("callback.Replay %s: %w", route, err)
		}
		if skipReason != "" {
			// 与上面兜底分支一致：回放的目的就是补投，没投出去要让操作者看见。
			return fmt.Errorf("callback.Replay %s: %w", route, &SkipError{Reason: skipReason})
		}
		return nil
	}
	if tenantID != nil {
		return ErrTenantLocalReplay
	}
	if err := h.Handle(ctx, m); err != nil {
		return fmt.Errorf("callback.Replay 处理 %s: %w", route, err)
	}
	return nil
}
