// Package wxopen 是微信开放平台（第三方平台）的 HTTP 客户端。
// 本包只懂微信协议，不含任何业务逻辑，也不 import 任何 internal 包。
package wxopen

import (
	"errors"
	"fmt"
)

// 微信表示"当前 access_token 不可用"的错误码。命中这些码时应作废本地缓存、
// 重新取号并重试一次；其它错误码原样冒泡。
const (
	ErrCodeInvalidCredential = 40001 // invalid credential
	ErrCodeTokenExpired      = 42001 // access_token expired
	ErrCodeInvalidToken      = 40014 // invalid access_token
)

// APIError 是微信返回的业务错误。
// 注意：微信的错误响应 HTTP 状态码通常仍是 200，错误信息在 JSON 体里。
type APIError struct {
	ErrCode int
	ErrMsg  string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("wxopen: 微信接口返回 errcode=%d errmsg=%q", e.ErrCode, e.ErrMsg)
}

// IsTokenInvalid 判断错误是否表示 access_token 失效，用于触发一次自愈重试。
func IsTokenInvalid(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	switch apiErr.ErrCode {
	case ErrCodeInvalidCredential, ErrCodeTokenExpired, ErrCodeInvalidToken:
		return true
	default:
		return false
	}
}
