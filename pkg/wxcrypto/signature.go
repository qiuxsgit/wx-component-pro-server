// Package wxcrypto 实现微信开放平台回调报文的签名校验与 AES 加解密。
// 本包不依赖任何 internal 包，可独立测试。
package wxcrypto

import (
	"crypto/sha1"
	"crypto/subtle"
	"encoding/hex"
	"sort"
	"strings"
)

// Sign 按微信规则计算 msg_signature：
// 把 token / timestamp / nonce / encrypt 四项字典序排序后拼接，取 SHA1 十六进制。
func Sign(token, timestamp, nonce, encrypt string) string {
	items := []string{token, timestamp, nonce, encrypt}
	sort.Strings(items)
	sum := sha1.Sum([]byte(strings.Join(items, "")))
	return hex.EncodeToString(sum[:])
}

// VerifySignature 校验签名，用常数时间比较避免时序侧信道。
func VerifySignature(token, timestamp, nonce, encrypt, want string) bool {
	got := Sign(token, timestamp, nonce, encrypt)
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}
