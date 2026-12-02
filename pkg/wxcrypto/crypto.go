package wxcrypto

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"fmt"
)

// encodingAESKeyLen 是微信 EncodingAESKey 的固定长度（base64 去掉末尾 '=' 后）。
const encodingAESKeyLen = 43

// wxPKCS7BlockSize 是微信 PKCS7 填充的块大小。
//
// [重要] 是 32，**不是** AES 的 16。微信官方示例的 PKCS7Encoder.block_size = 32，
// 报文按 32 字节补齐，因此合法的填充长度可以一直到 32。这里若用 aes.BlockSize 当上界，
// 填充长度落在 17..32 的报文（按 32 补齐时约占一半）会被判成「非法填充长度」直接丢掉 ——
// 2026-09-15 线上就是这样丢了一条 weapp_audit_success（填充长度 28）。
//
// 这类丢失格外难查：解密失败发生在**落库之前**，回调流水里一行都不会留，
// 微信侧也只看到 `success` 不会重推，唯一的痕迹是日志里那条 `callback: 处理失败`。
const wxPKCS7BlockSize = 32

// Crypto 持有解密所需的密钥与身份信息，启动时构造一次、常驻复用。
type Crypto struct {
	token  string
	aesKey []byte // 32 字节
	appID  string
}

// New 构造解密器。EncodingAESKey 必须为 43 位，补 '=' 后 base64 解出 32 字节密钥。
func New(token, encodingAESKey, appID string) (*Crypto, error) {
	if len(encodingAESKey) != encodingAESKeyLen {
		return nil, fmt.Errorf("wxcrypto.New: EncodingAESKey 长度应为 %d, got %d", encodingAESKeyLen, len(encodingAESKey))
	}
	key, err := base64.StdEncoding.DecodeString(encodingAESKey + "=")
	if err != nil {
		return nil, fmt.Errorf("wxcrypto.New: 解码 EncodingAESKey: %w", err)
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("wxcrypto.New: AES 密钥应为 32 字节, got %d", len(key))
	}
	return &Crypto{token: token, aesKey: key, appID: appID}, nil
}

// Token 返回校验签名用的 token。
func (c *Crypto) Token() string { return c.token }

// AppID 返回本服务商自身的 appid，用于校验解出的报文归属。
func (c *Crypto) AppID() string { return c.appID }

// Decrypt 解出明文报文与报文声明的 appid。
// 明文结构：random(16) + msgLen(4, 大端) + msg + appid
func (c *Crypto) Decrypt(encrypted string) ([]byte, string, error) {
	cipherData, err := base64.StdEncoding.DecodeString(encrypted)
	if err != nil {
		return nil, "", fmt.Errorf("wxcrypto.Decrypt: base64 解码: %w", err)
	}
	if len(cipherData) == 0 || len(cipherData)%aes.BlockSize != 0 {
		return nil, "", fmt.Errorf("wxcrypto.Decrypt: 密文长度 %d 非块大小整数倍", len(cipherData))
	}

	block, err := aes.NewCipher(c.aesKey)
	if err != nil {
		return nil, "", fmt.Errorf("wxcrypto.Decrypt: 构造 cipher: %w", err)
	}
	plain := make([]byte, len(cipherData))
	cipher.NewCBCDecrypter(block, c.aesKey[:aes.BlockSize]).CryptBlocks(plain, cipherData)

	plain, err = pkcs7Unpad(plain)
	if err != nil {
		return nil, "", fmt.Errorf("wxcrypto.Decrypt: %w", err)
	}
	if len(plain) < 20 {
		return nil, "", fmt.Errorf("wxcrypto.Decrypt: 明文长度 %d 不足 20 字节", len(plain))
	}

	msgLen := int(binary.BigEndian.Uint32(plain[16:20]))
	if msgLen < 0 || 20+msgLen > len(plain) {
		return nil, "", fmt.Errorf("wxcrypto.Decrypt: 报文长度字段 %d 越界（明文 %d 字节）", msgLen, len(plain))
	}

	msg := plain[20 : 20+msgLen]
	appID := string(plain[20+msgLen:])
	return msg, appID, nil
}

// Encrypt 按微信格式加密：random(16) + msgLen(4, 大端) + msg + appid，
// PKCS7 补齐后 AES-256-CBC 加密，再 base64。
//
// 本轮的唯一调用方是测试（回调一律返回明文 success，不需要加密回包）；
// S4 做授权方被动回复时，加密回包走的就是这里。
func (c *Crypto) Encrypt(plaintext []byte, appID string) (string, error) {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", fmt.Errorf("wxcrypto.Encrypt: 生成随机前缀: %w", err)
	}

	var buf bytes.Buffer
	buf.Write(random[:])
	if err := binary.Write(&buf, binary.BigEndian, uint32(len(plaintext))); err != nil {
		return "", fmt.Errorf("wxcrypto.Encrypt: 写长度: %w", err)
	}
	buf.Write(plaintext)
	buf.WriteString(appID)

	padded := pkcs7Pad(buf.Bytes(), wxPKCS7BlockSize)
	block, err := aes.NewCipher(c.aesKey)
	if err != nil {
		return "", fmt.Errorf("wxcrypto.Encrypt: 构造 cipher: %w", err)
	}
	out := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, c.aesKey[:aes.BlockSize]).CryptBlocks(out, padded)

	return base64.StdEncoding.EncodeToString(out), nil
}

func pkcs7Pad(data []byte, blockSize int) []byte {
	n := blockSize - len(data)%blockSize
	return append(data, bytes.Repeat([]byte{byte(n)}, n)...)
}

func pkcs7Unpad(data []byte) ([]byte, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("pkcs7Unpad: 空数据")
	}
	n := int(data[len(data)-1])
	if n < 1 || n > wxPKCS7BlockSize || n > len(data) {
		return nil, fmt.Errorf("pkcs7Unpad: 非法填充长度 %d", n)
	}
	for _, b := range data[len(data)-n:] {
		if int(b) != n {
			return nil, fmt.Errorf("pkcs7Unpad: 填充字节不一致")
		}
	}
	return data[:len(data)-n], nil
}
