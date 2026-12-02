# 微信开放平台业务规则

> 微信侧的「外部事实」：协议要求、字段语义、重试行为。这些不是我们能选的，
> 写错就是线上静默丢数据。

## [重要] 微信的 PKCS7 块大小是 32，不是 AES 的 16

回调报文按 **32 字节**补齐（微信官方示例 `PKCS7Encoder.block_size = 32`），合法填充长度是 1..32。
拿 `aes.BlockSize`（16）当上界，填充长度 17..32 的报文——**约一半**——会被判成「非法填充长度」丢掉。

```go
// ✅ 正确
const wxPKCS7BlockSize = 32
if n < 1 || n > wxPKCS7BlockSize || n > len(data) { ... }

// ❌ 错误：约一半的真实报文解不开
if n < 1 || n > aes.BlockSize || n > len(data) { ... }
```

**为什么难查**：解密失败在**落库之前**，`callback_event` 一行不留；`/wx` 照常回 `success`，
微信不重推；唯一痕迹是日志里一条 `callback: 处理失败`。2026-09-15 线上因此丢了一条
`weapp_audit_success`，而 ticket 每 10 分钟一推能自愈，把这个 bug 掩盖了很久。

**测试要点**：造密文的 helper 必须**独立**按 32 补齐。它与实现共用同一个块大小时，
round-trip 测试会「两侧同错」全绿 —— 这次就是这样漏掉的。
回归守卫见 `pkg/wxcrypto/crypto_test.go` 的 `TestDecryptAcceptsPadLenAbove16`。
