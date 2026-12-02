package token

import (
	"fmt"
	"time"
)

// DefaultExpirySafetyPad 是 access_token 提前作废的默认安全垫时长，留出时钟漂移
// 与网络往返的余量。component_access_token 与 authorizer_access_token 共用同一个值。
const DefaultExpirySafetyPad = 5 * time.Minute

// ExpiresAtFrom 把微信返回的 expires_in 换算成本地过期时刻，并提前 pad 作废，
// 留出时钟漂移与网络往返余量。
//
// expiresIn <= 0 直接报错而非静默接受：那会让缓存 TTL 变成非正数、写缓存被跳过、
// 每个请求都去取号——一次畸形响应就能变成持续的取号风暴，把有配额的接口打进限流。
func ExpiresAtFrom(expiresIn int, pad time.Duration) (time.Time, error) {
	if expiresIn <= 0 {
		return time.Time{}, fmt.Errorf("token.ExpiresAtFrom: expires_in=%d 非法（微信畸形响应）", expiresIn)
	}

	ttl := time.Duration(expiresIn) * time.Second
	expiresAt := time.Now().Add(ttl)
	if ttl > pad {
		expiresAt = expiresAt.Add(-pad)
	}
	return expiresAt, nil
}
