// Package secretbox 提供 AES-256-GCM 对称加解密，用于服务商凭据在库中的静态加密。
//
// 主密钥来自环境变量 CONFIG_ENCRYPTION_KEY，进程内只解密一次（bootstrap 装配时），
// 明文只存在于内存。本包不 import 任何 internal/ 包。
package secretbox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
)

// KeySize 是主密钥的字节数（AES-256）。hex 编码后为 64 个字符。
const KeySize = 32

// ErrDecrypt 是所有解密失败的统一出口：密钥不对、密文被篡改、格式非法都归它。
//
// [重要] 刻意不区分失败原因。区分了等于给调用方（进而给攻击者）一个预言机，
// 能靠错误类型区分「密钥错」和「密文坏」，这是 AEAD 明确要避免的。
var ErrDecrypt = errors.New("secretbox: 解密失败")

// Box 持有由主密钥构造的 AEAD，可并发使用。
type Box struct{ aead cipher.AEAD }

// New 用 hex 编码的 32 字节主密钥构造 Box。
func New(hexKey string) (*Box, error) {
	key, err := hex.DecodeString(hexKey)
	if err != nil {
		// [重要] 刻意不 %w 包裹底层错误：hex.InvalidByteError 的文本里带着那个
		// 非法字节本身（如 `invalid byte: U+007A 'z'`），而本函数的入参就是
		// CONFIG_ENCRYPTION_KEY —— 整套加密方案的根密钥。这个错误几乎必然被上层
		// 在启动失败时打进日志，包裹等于把根密钥的一个字符写进日志文件。
		// 「须为 hex 编码」已经是全部可操作信息，字节位置不值得用泄露去换。
		return nil, errors.New("secretbox.New: 主密钥须为 hex 编码")
	}
	if len(key) != KeySize {
		return nil, fmt.Errorf("secretbox.New: 主密钥须为 %d 字节（hex %d 字符），实际 %d 字节",
			KeySize, KeySize*2, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("secretbox.New: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("secretbox.New: %w", err)
	}
	return &Box{aead: aead}, nil
}

// Seal 加密明文，返回 base64(nonce ‖ ciphertext ‖ tag)。
// 每次调用重取随机 nonce，同一明文两次加密结果必然不同。
func (b *Box) Seal(plaintext string) (string, error) {
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("secretbox.Seal 取随机 nonce: %w", err)
	}
	sealed := b.aead.Seal(nonce, nonce, []byte(plaintext), nil)
	return base64.StdEncoding.EncodeToString(sealed), nil
}

// Open 解密 Seal 的产物。任何失败一律返回 ErrDecrypt，不透露具体原因。
func (b *Box) Open(encoded string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", ErrDecrypt
	}
	ns := b.aead.NonceSize()
	if len(raw) < ns {
		return "", ErrDecrypt
	}
	plain, err := b.aead.Open(nil, raw[:ns], raw[ns:], nil)
	if err != nil {
		return "", ErrDecrypt
	}
	return string(plain), nil
}
