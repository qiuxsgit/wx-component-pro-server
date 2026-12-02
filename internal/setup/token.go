// Package setup 承载首次启动初始化：一次性初始 token 的生命周期，
// 以及「建管理员账号 + 写服务商配置 + 就地装配」这条流程。
package setup

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
)

// tokenBytes 是初始 token 的随机字节数，hex 编码后 64 字符。
const tokenBytes = 32

// GenerateToken 生成一个新的初始 token。
func GenerateToken() (string, error) {
	buf := make([]byte, tokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("setup.GenerateToken: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// HashToken 返回 token 的 SHA-256 摘要（hex）。
//
// 存进 Redis 的是摘要而非原值：Redis 里躺一个能完成初始化的明文凭据没有必要，
// 而校验只需要比对摘要。
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// TokenMatches 常数时间比对摘要，避免按字节提前返回泄露前缀信息。
func TokenMatches(digest, candidate string) bool {
	if digest == "" || candidate == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(digest), []byte(HashToken(candidate))) == 1
}

// WriteTokenFile 把 token 写到指定路径，权限 0600，父目录不存在则创建。
// 这是 Jenkins 的做法：日志可能被集中采集走，文件是本机上更可靠的取回途径。
func WriteTokenFile(path, token string) error {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("setup.WriteTokenFile 建目录 %s: %w", dir, err)
		}
	}
	if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
		return fmt.Errorf("setup.WriteTokenFile %s: %w", path, err)
	}
	return nil
}

// RemoveTokenFile 删除 token 文件。文件不存在视为成功（幂等）。
func RemoveTokenFile(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("setup.RemoveTokenFile %s: %w", path, err)
	}
	return nil
}
