// Package authorizer 承载授权方（被服务商代管的公众号/小程序）的域逻辑。
package authorizer

import (
	"errors"
	"time"
)

// ErrNotFound 表示该授权方尚无记录（未授权，或存量未导入）。
var ErrNotFound = errors.New("authorizer: not found")

// Token 是一个授权方的令牌记录。
// RefreshToken 为空表示需要重新授权——微信不提供查询 refresh_token 的接口，
// 只有授权推送与 api_query_auth 会下发。
type Token struct {
	ID                    int64
	AuthorizerAppID       string
	AccessToken           string
	ExpiresAt             *time.Time
	RefreshToken          string
	RefreshTokenUpdatedAt *time.Time
	CreatedAt             time.Time
	UpdatedAt             time.Time
}
