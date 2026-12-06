// Package mpregistration manages attempts to create a mini program using an official account.
package mpregistration

import (
	"errors"
	"time"
)

type Status string

const (
	Awaiting   Status = "awaiting_confirmation"
	Processing Status = "processing"
	Succeeded  Status = "succeeded"
	Partial    Status = "partial"
	Failed     Status = "failed"
	Expired    Status = "expired"
	Cancelled  Status = "cancelled"
	Unknown    Status = "unknown"
)

const (
	authorizeExisting = "authorize_existing"
	contactPlatform   = "contact_platform"
)

var (
	ErrNotFound = errors.New("注册尝试不存在")
	ErrSource   = errors.New("这个公众号或服务号暂无快速注册资格，请检查认证和授权权限")
	ErrOrigin   = errors.New("微信回跳地址无效")
	ErrState    = errors.New("微信确认链接无效")
	ErrTicket   = errors.New("此微信确认凭证已被使用")
	ErrPlatform = errors.New("服务商尚未初始化")
)

type Actor struct {
	TenantID       int64
	AccountID      int64
	SessionVersion int64
}

type Source struct {
	AppID       string `json:"appid"`
	Name        string `json:"nick_name"`
	ServiceType int8   `json:"service_type"`
}

type Attempt struct {
	ID           int64     `json:"id,string"`
	SourceAppID  string    `json:"source_appid"`
	SourceName   string    `json:"source_name"`
	Status       Status    `json:"status"`
	AppID        string    `json:"appid,omitempty"`
	Verification string    `json:"verification"`
	Recovery     string    `json:"recovery,omitempty"`
	Message      string    `json:"message,omitempty"`
	RequestID    string    `json:"request_id,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	ExpiresAt    time.Time `json:"expires_at"`
}

type Conflict struct {
	Kind       string `json:"kind"`
	AttemptID  int64  `json:"attempt_id,string"`
	OwnAttempt bool   `json:"own_attempt,omitempty"`
}

type StartResult struct {
	Attempt  *Attempt  `json:"attempt,omitempty"`
	URL      string    `json:"url,omitempty"`
	Conflict *Conflict `json:"conflict,omitempty"`
}

type storedAttempt struct {
	Attempt
	tenantID  int64
	accountID int64
	stateHash []byte
	pastDue   bool
}

func (a storedAttempt) status() Status {
	if a.pastDue {
		switch a.Status {
		case Awaiting:
			return Expired
		case Processing:
			if a.AppID != "" {
				return Partial
			}
			return Unknown
		}
	}
	return a.Status
}
