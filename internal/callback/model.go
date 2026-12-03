// Package callback 承载微信回调的接收管线：验签、解密、幂等、落库、路由。
package callback

import (
	"errors"
	"time"
)

// 回调来源。
const (
	SourceComponent  int8 = 1 // 服务商全局回调
	SourceAuthorizer int8 = 2 // 授权方消息与事件
)

// 处理状态。
//
// StatusSkipped 的语义是「已落库，**明确决定不处理**」，与 StatusReceived
// （刚收到、还没处理完）刻意分开：加它之前「未注册处理器」的报文永远停在
// 0 received，与真正在处理中的行混在一起，管理端筛不出来。
const (
	StatusReceived  int8 = 0
	StatusSucceeded int8 = 1
	StatusFailed    int8 = 2
	StatusSkipped   int8 = 3
)

// Event 是一条回调流水。
// Payload 落全量解密内容（含凭据），用于审计与重放，这是明确的产品决定。
type Event struct {
	TenantID        *int64
	ID              int64
	Source          int8
	AuthorizerAppID string
	InfoType        string
	MsgType         string
	IdempotencyKey  string
	RawEncrypted    string
	Payload         []byte
	ProcessStatus   int8
	ProcessError    string
	ReceivedAt      time.Time
}

// ErrEventNotFound 表示按 id 找不到流水。
var ErrEventNotFound = errors.New("callback: 流水不存在")

// TenantScope limits reads to the tenant snapshot and optionally the user assignment.
type TenantScope struct {
	TenantID  int64
	AccountID *int64
}

// ListFilter 是回调流水的查询条件。零值表示不过滤该维度。
type ListFilter struct {
	Scope           *TenantScope
	InfoType        string
	AuthorizerAppID string
	// Status 为 nil 表示不按处理状态过滤；指向 StatusFailed 即只看失败的。
	// 取值范围 0..3，含 StatusSkipped。
	Status *int8
	Limit  int
	Offset int
}

// InsertMode 是 InsertOrReclaim 的三种结局。
//
// 它把「撞幂等键」这件事从「一律跳过」细分开，是本轮「让微信重推真的有用」那条
// 不变量的另一半：Redis 键被删 + 原行是 failed，重推才能落到 ModeReclaimed 重跑一遍。
type InsertMode int8

const (
	// ModeFresh 是新插入的一行，正常首次投递。
	ModeFresh InsertMode = iota
	// ModeReclaimed 表示撞键但原行是 failed，已 CAS 抢占并复用该行重来一次。
	// Event.ID 会被回填成原行的 id —— 后续 MarkProcessed 打在同一行上，不产生新流水。
	ModeReclaimed
	// ModeSkip 表示撞键且不该重来（原行是 received / succeeded / skipped，
	// 或 CAS 没抢到）。调用方应当什么也不做并回 success。
	ModeSkip
)

// Attempt 说明这次投递是怎么来的，随请求头 X-Wxc-Delivery 一路交给下游，
// 让它能把「新消息」和「我可能已经处理过」分开对待。
type Attempt string

const (
	// AttemptInitial 是首次投递（ModeFresh）。
	AttemptInitial Attempt = "initial"
	// AttemptRetry 是微信重推触发的重试（ModeReclaimed）。
	AttemptRetry Attempt = "retry"
	// AttemptReplay 是管理端手工回放。
	AttemptReplay Attempt = "replay"
)

// Delivery 是一次投递的元信息。
//
// [重要] 它刻意**不塞进 Message**：Message 是「报文解出来的东西」，而这三样是
// 「这次投递的元信息」。塞进去会跟着 payloadJSON() 一起落进 payload 列
// （自己的 id 出现在自己的 payload 里），语义是脏的。
type Delivery struct {
	TenantID       *int64 // Nil for legacy callbacks and explicit platform replay.
	EventID        int64
	IdempotencyKey string
	Attempt        Attempt
}
