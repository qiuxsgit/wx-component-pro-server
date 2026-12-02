// Package tokenaudit 记录「谁在什么时候申请了哪个账号的 access_token」。
//
// [重要] 本包永远不接触 token 值本身。Record 里没有、也不允许加放令牌值的字段——
// 与 /inner/authorizer 不返回 token 是同一条铁律。与 callback_event.payload 的差异
// 要分清：那张表有意存明文凭据是为了支撑**重放**，审计没有重放需求，
// 存了就是纯增加泄露面。
package tokenaudit

import "time"

// CallerKind 是审计主体的类型。与 token_audit.caller_kind 一一对应。
type CallerKind int8

const (
	// CallerDownstream 是下游服务，经 /inner 取用令牌。
	CallerDownstream CallerKind = 1
	// CallerAdmin 是管理员，经 /api/admin/v1 人工作废重取。
	CallerAdmin CallerKind = 2
	// CallerSystem 是本服务自身，令牌状态机向微信取号。
	CallerSystem CallerKind = 3
)

// TokenKind 是被申请的令牌类型。与 token_audit.token_kind 一一对应。
type TokenKind int8

const (
	// TokenComponent 是服务商令牌（component_access_token）。
	TokenComponent TokenKind = 1
	// TokenAuthorizer 是授权方令牌（authorizer_access_token）。
	TokenAuthorizer TokenKind = 2
)

// Action 是这一行记录的动作。与 token_audit.action 一一对应。
type Action int8

const (
	// ActionIssue 是取用：调用方来要一次令牌（缓存命中与否都算）。
	ActionIssue Action = 1
	// ActionForceRefresh 是人工作废重取：管理员点了作废按钮。
	ActionForceRefresh Action = 2
	// ActionFetch 是向微信取号：令牌真的发生了一次轮换。
	//
	// [重要] 它刻意不叫「自动刷新」。ForceRefresh 也走同一条取号路径，所以人工作废
	// 会落两行——一行 ActionForceRefresh 记「管理员申请了作废」，一行 ActionFetch 记
	// 「令牌确实重取了」，两者可能一成一败。叫「自动」会与前者的行对不上账。
	ActionFetch Action = 3
)

// ResultCodeFetchFailed 是本服务向微信取号失败时的 result_code。
//
// 取号失败没有对应的 /inner 码或 HTTP 状态码可用 —— 它根本不在某次外部请求的语境里。
// 用一个独立的小整数而非硬塞 1003，是为了让「下游收到 1003」与「后台取号失败」
// 在列表上一眼分得开。具体原因看 fail_reason。
const ResultCodeFetchFailed = 1

const (
	// CallerUnknown 是下游没带 X-Caller 头时的 caller 值。
	CallerUnknown = "unknown"
	// CallerSystemName 是本服务自身发起取号时的 caller 值。
	CallerSystemName = "system"
)

// 各字符串字段的上限，与 token_audit 的列宽一一对应（按字符数，不是字节数）。
const (
	maxCaller      = 64
	maxClientIP    = 45
	maxUserAgent   = 255
	maxTargetAppID = 32
	maxFailReason  = 255
	maxRequestID   = 64
)

// Record 是一条审计流水。
type Record struct {
	Caller      string
	CallerKind  CallerKind
	ClientIP    string
	UserAgent   string
	TokenKind   TokenKind
	TargetAppID string
	Action      Action
	// ResultCode 为 0 表示成功。/inner 填 1001-1004，管理端填 HTTP 状态码。
	//
	// [重要] 1005（系统未初始化）不会出现在这里：middleware.RequireInitialized 挂在
	// 整个 /inner 组级最前，未初始化时它在路由级审计中间件之前就短路了。这不是缺陷——
	// 未初始化时本就没有任何令牌可发，那是部署态问题而非取用行为。
	ResultCode int
	FailReason string
	RequestID  string
	CreatedAt  time.Time
}

// ListFilter 是审计流水的查询条件。零值表示不过滤该维度。
type ListFilter struct {
	Caller      string
	TargetAppID string
	TokenKind   *TokenKind
	Action      *Action
	// OnlyFailed 为 nil 表示不按成败过滤；true 只看失败，false 只看成功。
	// 刻意不暴露具体 result_code：调用方关心的是成败两档，
	// 具体码是排障时看单行的事。
	OnlyFailed *bool
	// Start / End 是 created_at 的半开区间 [Start, End)。零值表示该端不设界。
	//
	// [重要] handler 层一定会给它们填上默认值（最近 24 小时），
	// 不传不等于查全表 —— 理由见 adminapi 的 listTokenAudit。
	Start  time.Time
	End    time.Time
	Limit  int
	Offset int
}
