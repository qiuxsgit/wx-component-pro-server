// Package mpversion 承载小程序版本流水（mp_version 表）。
//
// [重要] 这张表存在的唯一理由：微信提供 POST /wxa/commit 上传代码，却**没有**
// 提供把体验版信息查回来的接口。commit 之后版本号、模板 ID、描述微信一概不还，
// 不本地记账，「体验版」这一格就永远是空的。
//
// 四个区域（体验版 / 审核中 / 待发布 / 线上版）是**并行**的，不是线性流程：
// 审核期间可以再传体验版，线上版与体验版可以长期不同步，审核可以中途撤回。
package mpversion

import (
	"errors"
	"time"
)

// ErrNotFound 表示按条件找不到版本行。
var ErrNotFound = errors.New("mpversion: 版本记录不存在")

// 版本所处的阶段。
//
// [重要] 这些字符串会落库，改动即为数据迁移，不要"顺手改个更好听的名字"。
const (
	// StageCommitted：已上传代码生成体验版，尚未提审。
	StageCommitted = "committed"
	// StageAuditing：已提交审核，等待微信回调。
	StageAuditing = "auditing"
	// StageAuditOK：审核通过，尚未发布。
	StageAuditOK      = "audit_ok"
	StageAuditExpired = "audit_expired" // 已通过，已被更新的待发布版替代。
	// StageAuditFail：审核被驳回。
	StageAuditFail = "audit_fail"
	// StageReleased：已发布为线上版。
	StageReleased = "released"
	// StageSuperseded：曾是线上版，被后来的发布或回退顶替。
	StageSuperseded = "superseded"
)

const (
	AutoNone       = "none"
	AutoRunning    = "running"
	AutoSuccess    = "success"
	AutoFailed     = "failed"
	ReleaseUnknown = "发布结果未知，请先核对微信侧线上版本"
)

// AuditEvidence 仅用于截图归属判断。单独保存证据对应的单号，防止滚动升级中旧实例复用版本行时沿用上次证据。
type AuditEvidence struct {
	AuditEvidenceID           int64
	AuditTenantID             int64
	AuditBoundAt              *time.Time
	AuditSubmittedAt          int64 // 微信或本地提审时间，Unix 秒；0 表示未知。
	AuditScreenshotUnverified bool  // 保留原始反馈，但无证据证明回调素材属于本单。
}

// Version 是一次版本尝试。
type Version struct {
	AuditEvidence     `json:"-"`
	AutoRelease       bool
	AutoReleaseStatus string
	AutoReleaseError  string
	ID                int64
	AuthorizerAppID   string
	TemplateID        int64
	UserVersion       string
	UserDesc          string
	ExtJSON           string
	Stage             string
	AuditID           int64
	AuditReason       string
	AuditScreenshot   string
	Note              string
	CommittedAt       *time.Time
	AuditedAt         *time.Time
	ReleasedAt        *time.Time
	CreatedAt         time.Time
	UpdatedAt         time.Time
}
