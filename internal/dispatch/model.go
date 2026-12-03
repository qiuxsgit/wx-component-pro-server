// Package dispatch 承载「授权方事件下推」：把微信直推来的授权方消息与事件
// 同步转发给该授权方自己的下游业务服务，并把下游的回复原样交回给微信。
//
// 本域分**管理面**与**数据面**两半，各自被不同调用方消费：
//   - 管理面：Repository + Service，供 adminapi 的四个端点读写下推配置
//   - 数据面：Forwarder，实现 callback.ReplyingHandler，装进回调管线的兜底槽位
//
// 刻意**没有** handler.go —— 本域不是 HTTP 入口，与 mpdev / reconcile 同形。
//
// [重要] 服务商侧只做通道：消息内容、自动回复策略、用户体系全部归下游。
// 本域记录的目的只有一个——支撑回放。
package dispatch

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// ErrNoEndpoint 表示该授权方没有配置事件下推地址。
//
// 它不是故障：严格逐授权方配是设计选择，没配就是不转发。管线据此把流水标成
// StatusSkipped 并照常回 success —— 地址不会在微信 20 秒的重推窗口里被人配上，
// 重推三次只换来一条用户可见的「服务出现故障」。补救是配好之后用管理端回放。
var ErrNoEndpoint = errors.New("dispatch: 该授权方未配置事件下推地址")

// ErrDisabled 表示配置存在但已被停用（下游维护窗口）。语义同上：跳过，不重推。
var ErrDisabled = errors.New("dispatch: 该授权方的事件下推已停用")

// Row 是 authorizer_endpoint 的一行，secret 列**进出恒为密文**。
//
// 与 Endpoint 分成两个类型的理由和 systemconfig 的 Row / config.ComponentConfig 完全一致：
// 让「明文只在 service 层短暂存在」这条边界有一个类型层面的落点，
// repository 拿不到明文，也就没有把它写进日志或 SQL 的机会。
type Row struct {
	ID              int64
	AuthorizerAppID string
	URL             string
	SecretEnc       string
	Enabled         bool
	PublicOnly      bool
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// Endpoint 是 service 层的下推配置。
//
// [重要] Secret 的含义**由方法决定**，不要凭字段名猜：
//   - Service.Get 出的是**掩码**（wxc_ep_9f2b••••••••3c7a）
//   - Service.Resolve 出的是**明文**，且只给 Forwarder
//   - Service.Save / RotateSecret 的明文走各自的返回值，不塞进这里
type Endpoint struct {
	AuthorizerAppID string
	URL             string
	Secret          string
	Enabled         bool
	PublicOnly      bool
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// secretPrefix 是密钥的固定前缀，让它在日志或配置文件里一眼可辨来源。
const secretPrefix = "wxc_ep_"

// secretHexLen 是前缀之后的 hex 长度（32 字节 crypto/rand）。
const secretHexLen = 64

// GenerateSecret 生成一个新的下推签名密钥：wxc_ep_ + 64 hex，共 71 字符。
//
// [重要] 这个值是**本服务签发给下游**的，不是微信凭据 —— 一次性明文展示是它唯一的
// 分发方式（见 Service.RotateSecret 的注释）。但它仍然绝不进日志。
func GenerateSecret() (string, error) {
	buf := make([]byte, secretHexLen/2)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("dispatch.GenerateSecret: %w", err)
	}
	return secretPrefix + hex.EncodeToString(buf), nil
}

// MaskSecret 把密钥收成可以出接口的掩码形态：前缀 + 前 4 + 圆点 + 后 4。
//
// 短到取不出前后 4 位的值（只可能来自手工改库）整体打掉，绝不退化成"原样返回"——
// 那会让一次异常数据变成一次泄露。
func MaskSecret(secret string) string {
	body := strings.TrimPrefix(secret, secretPrefix)
	if len(body) < 8 {
		return secretPrefix + "••••••••"
	}
	return secretPrefix + body[:4] + "••••••••" + body[len(body)-4:]
}

// maxURLLen 对应 authorizer_endpoint.url 列宽 VARCHAR(512)。
const maxURLLen = 512

// InvalidURLError 表示下推地址没过校验。
//
// Reason 是**给人看的原文**（哪一条规则没过），adminapi 直接把它当 400 的 message 用：
// 这类错误的全部价值就是说清哪里填错了，翻译成一句统一的「参数不合法」等于把它扔掉。
type InvalidURLError struct{ Reason string }

func (e *InvalidURLError) Error() string { return "dispatch: 下推地址不合法：" + e.Reason }

func badURL(format string, args ...any) error {
	return &InvalidURLError{Reason: fmt.Sprintf(format, args...)}
}

// ValidateURL 校验下推地址。
//
// [重要] **刻意不封杀内网地址**：下游本来就大概率在内网，这是功能不是漏洞。
// 能配这个的人已经过了管理员会话，他本来就能做更多事。管理端界面对 http:// 给橙色
// 提示（明文传输），但不阻止保存。
//
// 拒绝 user:pass@ 与 fragment 的理由是它们对一个「服务端 POST 目标」毫无意义，
// 出现即说明填错了；早拒比让它在转发时静默失败好查。
func ValidateURL(raw string) error { return validateURL(raw, false) }

// ValidatePublicURL checks tenant-supplied endpoint URLs. Hostnames are also checked at connection time.
func ValidatePublicURL(raw string) error { return validateURL(raw, true) }

func validateURL(raw string, publicOnly bool) error {
	if raw == "" {
		return badURL("不能为空")
	}
	if len(raw) > maxURLLen {
		return badURL("过长（%d 字符，上限 %d）", len(raw), maxURLLen)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return badURL("无法解析：%v", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return badURL("协议须为 http 或 https，实际 %q", u.Scheme)
	}
	if u.Host == "" {
		return badURL("缺少主机名")
	}
	if u.User != nil {
		return badURL("不得带 user:pass@")
	}
	if u.Fragment != "" || strings.Contains(raw, "#") {
		return badURL("不得带 # 片段")
	}
	if publicOnly {
		host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
		if host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") {
			return badURL("租户下推地址须指向公网")
		}
		if ip, err := netip.ParseAddr(host); err == nil && !isPublicIP(ip) {
			return badURL("租户下推地址须指向公网")
		}
	}
	return nil
}
