// Package component 承载服务商自身的域逻辑：票据接收、令牌签发。
package component

import (
	"errors"
	"time"
)

// 服务商级凭据的种类。
const (
	KindVerifyTicket = "verify_ticket"
	KindAccessToken  = "access_token"
)

// ErrNotFound 表示凭据尚未落库（如服务刚上线、还没收到第一张 ticket）。
var ErrNotFound = errors.New("component: secret not found")

// Secret 是一条服务商级单例凭据。
type Secret struct {
	ID             int64
	ComponentAppID string
	Kind           string
	Value          string
	ExpiresAt      *time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
}
