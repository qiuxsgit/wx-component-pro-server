// Package mpfiling 管理同一工作空间内的小程序认证、备案申请及可复用资料。
package mpfiling

import (
	"errors"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

var (
	ErrScope        = errors.New("账号归属、授权或操作权限已变化")
	ErrConflict     = errors.New("申请已变更，请重新加载后核对")
	ErrInvalidDraft = errors.New("请检查申请资料，修改敏感字段时需重新完整填写")
	ErrMaterial     = errors.New("资料不存在、已删除或不适用于该位置")
)

// Scope 只能从会话及当前账号绑定生成。工作空间资料库不要求 AppID。
type Scope struct {
	TenantID, Actor, SessionVersion int64
	AppID, Ownership, UpdatedBy     string
	Platform, Manage, View, Delete  bool
}

type DraftInput struct {
	ID       string              `json:"id"`
	Revision int64               `json:"revision"`
	Kind     string              `json:"kind"`
	Step     int                 `json:"step"`
	Form     wxopen.CombinedData `json:"form"`
	Reuse    map[string]string   `json:"reuse,omitempty"`
	Remove   []string            `json:"remove,omitempty"`
}

type Draft struct {
	ID        string              `json:"id"`
	Revision  int64               `json:"revision"`
	Kind      string              `json:"kind"`
	Step      int                 `json:"step"`
	State     string              `json:"state"`
	UpdatedAt time.Time           `json:"updated_at"`
	UpdatedBy string              `json:"updated_by"`
	Form      wxopen.CombinedData `json:"form"`
	Refs      map[string]string   `json:"refs"`
}

// snapshot 只在加密后持久化。客户端不能指定核验、微信材料标识及办理链接。
type snapshot struct {
	Form                       wxopen.CombinedData
	Media                      map[string]string
	SMSVerified                bool
	RestrictHints              bool
	SubmittedAt                time.Time
	Reservation                int64
	PaymentProtectedUntil      time.Time
	Refilled, CheckRejection   bool
	VerifiedTask, FailedTask   string
	Paid, AuthPassed           bool
	SMSStatus                  int
	Hints                      []wxopen.FilingAuditField
	VerifyURL, AuthURL, PayURL string
	VerifyAt                   time.Time
}

type application struct {
	snapshot
	ID, Revision                               int64
	Kind, State                                string
	Step                                       int
	Refs                                       map[string]string
	TaskID, VerifyTaskID, ProcedureID, OrderID string
	Reason, UpdatedBy                          string
	UpdatedAt                                  time.Time
	Sending                                    bool
}
