package wxcrypto_test

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/binary"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxcrypto"
)

// wxPadBlockSize 是微信 PKCS7 填充的块大小（官方示例 PKCS7Encoder.block_size = 32）。
const wxPadBlockSize = 32

const (
	testToken  = "mytoken"
	testAESKey = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ" // 43 位
	testAppID  = "wx1234567890abcdef"
)

func newCrypto(t *testing.T) *wxcrypto.Crypto {
	t.Helper()
	c, err := wxcrypto.New(testToken, testAESKey, testAppID)
	if err != nil {
		t.Fatalf("wxcrypto.New() error = %v", err)
	}
	return c
}

// pkcs7PadForTest 是测试自己实现的 PKCS7 补齐，特意不调用 wxcrypto 包内未导出的
// pkcs7Pad——否则构造密文用的补齐逻辑和被测代码共享同一份实现，测试就失去了独立
// 校验的意义（等价于自己抄自己的作业）。
func pkcs7PadForTest(data []byte, blockSize int) []byte {
	n := blockSize - len(data)%blockSize
	if n == 0 {
		n = blockSize
	}
	return append(data, bytes.Repeat([]byte{byte(n)}, n)...)
}

// encryptPadded 是测试用的最小 AES-256-CBC 加密封装：调用方需保证 padded 已经是
// 块大小的整数倍（通常已完成合法或刻意构造成畸形的 PKCS7 填充）。用来给 Decrypt
// 喂入畸形/边界密文，不经过、也不依赖 wxcrypto.Encrypt。
func encryptPadded(t *testing.T, encodingAESKey string, padded []byte) string {
	t.Helper()
	key, err := base64.StdEncoding.DecodeString(encodingAESKey + "=")
	if err != nil {
		t.Fatalf("解码 EncodingAESKey: %v", err)
	}
	if len(padded)%aes.BlockSize != 0 {
		t.Fatalf("待加密数据长度 %d 非块大小整数倍", len(padded))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatalf("构造 AES cipher: %v", err)
	}
	out := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, key[:aes.BlockSize]).CryptBlocks(out, padded)
	return base64.StdEncoding.EncodeToString(out)
}

// referenceEncrypt 独立实现微信回调报文的加密封装：random(16) + msgLen(4, 大端) +
// msg + appid，PKCS7 补齐后 AES-256-CBC 加密（IV = 密钥前 16 字节）。
//
// 刻意不调用 wxcrypto.Encrypt：TestEncryptDecryptRoundTrip 只能证明 Encrypt 和
// Decrypt 互为逆运算——如果两者恰好共享同一个错误（例如都把长度字段写成小端、都
// 取错 IV、都调换了字段顺序），round-trip 测试依然会全绿，但对接真实微信服务器时
// 会完全解不出报文（本项目没有真实微信环境可对照，这类"两侧同错"是最危险的漏测）。
// 这个函数按微信文档独立手工拼装 + 加密，作为"已知答案"去单独校验 Decrypt，
// 与 signature_test.go 里 referenceSign 的思路完全一致。
// 请勿以"和 round-trip 测试重复"为由删除本函数或调用它的测试用例。
func referenceEncrypt(t *testing.T, encodingAESKey string, random [16]byte, msg []byte, appID string) string {
	t.Helper()

	key, err := base64.StdEncoding.DecodeString(encodingAESKey + "=")
	if err != nil {
		t.Fatalf("解码 EncodingAESKey: %v", err)
	}

	var buf bytes.Buffer
	buf.Write(random[:])
	var msgLen [4]byte
	binary.BigEndian.PutUint32(msgLen[:], uint32(len(msg))) // 显式大端：若实现改成小端，本测试必须失败
	buf.Write(msgLen[:])
	buf.Write(msg)
	buf.WriteString(appID)

	// [重要] 32 而非 aes.BlockSize：微信按 32 字节补齐（官方示例 PKCS7Encoder.block_size = 32）。
	// 这个函数扮演的是微信，补齐块大小写错会让整份测试与实现「两侧同错」——本文件开头
	// 警告过的正是这种漏测，它一度让填充长度 >16 的真实报文在线上被丢掉。
	padded := pkcs7PadForTest(buf.Bytes(), wxPadBlockSize)

	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatalf("构造 AES cipher: %v", err)
	}
	iv := key[:aes.BlockSize] // 显式用密钥前 16 字节作为 IV：若实现改用别的 IV，本测试必须失败
	out := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, padded)

	return base64.StdEncoding.EncodeToString(out)
}

func TestNewRejectsBadAESKey(t *testing.T) {
	cases := []struct {
		name string
		key  string
	}{
		{name: "太短", key: "abc"},
		{name: "空", key: ""},
		{name: "44位", key: strings.Repeat("a", 44)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := wxcrypto.New(testToken, tc.key, testAppID); err == nil {
				t.Fatal("New() error = nil, want error")
			}
		})
	}
}

func TestEncryptDecryptRoundTrip(t *testing.T) {
	c := newCrypto(t)
	want := []byte(`<xml><InfoType><![CDATA[component_verify_ticket]]></InfoType></xml>`)

	encrypted, err := c.Encrypt(want, testAppID)
	if err != nil {
		t.Fatalf("Encrypt() error = %v", err)
	}

	got, appID, err := c.Decrypt(encrypted)
	if err != nil {
		t.Fatalf("Decrypt() error = %v", err)
	}
	if string(got) != string(want) {
		t.Fatalf("Decrypt() = %q, want %q", got, want)
	}
	if appID != testAppID {
		t.Fatalf("Decrypt() appID = %q, want %q", appID, testAppID)
	}
}

// TestDecryptAgainstIndependentlyConstructedCiphertext 用测试自己独立拼装、独立
// 加密的密文（见 referenceEncrypt）校验 Decrypt，而不是靠 Encrypt/Decrypt 互相印证。
// 这是守住"两侧同错"这类漏测的关键用例，务必保留。
func TestDecryptAgainstIndependentlyConstructedCiphertext(t *testing.T) {
	c := newCrypto(t)

	var random [16]byte
	copy(random[:], "0123456789abcdef")
	want := []byte(`<xml><InfoType><![CDATA[component_verify_ticket]]></InfoType></xml>`)

	encrypted := referenceEncrypt(t, testAESKey, random, want, testAppID)

	got, appID, err := c.Decrypt(encrypted)
	if err != nil {
		t.Fatalf("Decrypt() error = %v", err)
	}
	if string(got) != string(want) {
		t.Fatalf("Decrypt() = %q, want %q", got, want)
	}
	if appID != testAppID {
		t.Fatalf("Decrypt() appID = %q, want %q", appID, testAppID)
	}
}

func TestDecryptRejectsGarbage(t *testing.T) {
	c := newCrypto(t)

	cases := []struct {
		name string
		in   string
	}{
		{name: "非 base64", in: "!!!not-base64!!!"},
		{name: "长度非块整数倍", in: "YWJj"},
		{name: "空", in: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := c.Decrypt(tc.in); err == nil {
				t.Fatal("Decrypt() error = nil, want error")
			}
		})
	}
}

// TestDecryptRejectsInconsistentPadding 覆盖 pkcs7Unpad 必须逐字节校验填充这一点。
// TestDecryptRejectsGarbage 里的三个畸形输入全都在 base64 解码 / 块长度检查这些
// 更早的步骤就短路了，从没真正走到 pkcs7Unpad——如果有人把该校验退化成"只看最后
// 一字节"，那三个用例依然全绿，发现不了问题。
func TestDecryptRejectsInconsistentPadding(t *testing.T) {
	c := newCrypto(t)

	// PKCS7 规则是"补了 n 个字节，这 n 个字节的值都必须是 n"。这里故意只让末字节
	// 合法（= 4），其余三个填充字节写成别的值：若实现退化成"只看最后一字节"，会
	// 误判这段数据合法而漏检。
	plain := bytes.Repeat([]byte{0x41}, aes.BlockSize+12) // 凑够需要补 4 字节的长度
	plain = append(plain, 3, 2, 1, 4)                     // 只有末字节等于填充长度 4，其余不一致
	encrypted := encryptPadded(t, testAESKey, plain)

	if _, _, err := c.Decrypt(encrypted); err == nil {
		t.Fatal("Decrypt() error = nil, want error（PKCS7 填充字节不一致应被拒绝）")
	}
}

// TestDecryptAcceptsPadLenAbove16 钉住「微信的 PKCS7 块大小是 32」。
//
// [重要] 这是 2026-09-15 线上丢掉一条 weapp_audit_success 的直接原因：pkcs7Unpad 曾拿
// aes.BlockSize（16）当填充长度上界，于是填充长度 17..32 的报文——按 32 补齐时约占一半——
// 被判成「非法填充长度」。失败发生在落库之前，回调流水里什么都不会留下，微信侧只看到
// success 也不会重推，那条事件就此永久丢失。
//
// 请勿以「和 round-trip 测试重复」为由删除：round-trip 两端共用同一份实现，改回 16
// 照样全绿，只有这个用例会红。
func TestDecryptAcceptsPadLenAbove16(t *testing.T) {
	c := newCrypto(t)

	// 挑一个长度让补齐后的填充长度正好是 28 —— 线上那条失败报文就是 28。
	msg := []byte(strings.Repeat("x", 30))
	var buf bytes.Buffer
	buf.Write(make([]byte, 16)) // random 前缀，内容不参与校验
	var msgLen [4]byte
	binary.BigEndian.PutUint32(msgLen[:], uint32(len(msg)))
	buf.Write(msgLen[:])
	buf.Write(msg)
	buf.WriteString(testAppID)

	padded := pkcs7PadForTest(buf.Bytes(), wxPadBlockSize)
	if n := int(padded[len(padded)-1]); n != 28 {
		t.Fatalf("构造有误：填充长度 = %d, want 28（本用例要覆盖的正是 >16 的填充）", n)
	}

	got, appID, err := c.Decrypt(encryptPadded(t, testAESKey, padded))
	if err != nil {
		t.Fatalf("Decrypt() error = %v（填充长度 28 是微信的合法填充，必须能解开）", err)
	}
	if string(got) != string(msg) {
		t.Fatalf("Decrypt() msg = %q, want %q", got, msg)
	}
	if appID != testAppID {
		t.Fatalf("Decrypt() appID = %q, want %q", appID, testAppID)
	}
}

// TestDecryptRejectsShortPlaintext 覆盖"去填充后明文长度不足 20 字节"这道边界检查：
// 明文至少要能放下 random(16) + msgLen(4) 才有意义，否则读 msgLen 字段本身就会越界。
func TestDecryptRejectsShortPlaintext(t *testing.T) {
	c := newCrypto(t)

	short := []byte("hi!!!") // 5 字节，远小于 20
	padded := pkcs7PadForTest(short, aes.BlockSize)
	encrypted := encryptPadded(t, testAESKey, padded)

	if _, _, err := c.Decrypt(encrypted); err == nil {
		t.Fatal("Decrypt() error = nil, want error（明文不足 20 字节应被拒绝）")
	}
}

// TestDecryptRejectsOutOfRangeMsgLen 覆盖 msgLen 字段越界检查：msgLen 声称的长度
// 超出了明文实际剩余的数据量，Decrypt 必须拒绝而不是越界切片。
func TestDecryptRejectsOutOfRangeMsgLen(t *testing.T) {
	c := newCrypto(t)

	random := bytes.Repeat([]byte{0x11}, 16)
	msg := []byte("short-msg")

	var buf bytes.Buffer
	buf.Write(random)
	var msgLenField [4]byte
	binary.BigEndian.PutUint32(msgLenField[:], 9999) // 远超 msg+appid 实际长度，故意越界
	buf.Write(msgLenField[:])
	buf.Write(msg)
	buf.WriteString(testAppID)

	padded := pkcs7PadForTest(buf.Bytes(), aes.BlockSize)
	encrypted := encryptPadded(t, testAESKey, padded)

	if _, _, err := c.Decrypt(encrypted); err == nil {
		t.Fatal("Decrypt() error = nil, want error（msgLen 越界应被拒绝）")
	}
}
