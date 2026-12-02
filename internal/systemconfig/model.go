// Package systemconfig 读写 system_config 单行表：服务商自身配置与初始化标记。
//
// Repository 只碰密文，加解密边界收在 Service —— 这样「明文什么时候存在」
// 只有一处可查。
package systemconfig

import (
	"errors"
	"time"
)

// ErrNotInitialized 表示 system_config 无行或未盖初始化时间：系统尚未初始化。
var ErrNotInitialized = errors.New("systemconfig: 系统尚未初始化")

// ErrAlreadyInitialized 表示初始化写入撞上了 uk_system_config_singleton：
// 已经有另一次初始化先落库了。
//
// [重要] 它只由 insert-only 的 Create/Init 产生，不由 Save 产生 ——
// 「谁先谁后」这件事交给数据库唯一键裁决，进程内的读判断在多实例下不成立。
var ErrAlreadyInitialized = errors.New("systemconfig: 系统已初始化")

// Row 是 system_config 的一行。三项 *Enc 列是 AES-GCM 密文，不含明文。
type Row struct {
	ID                int64
	ComponentAppID    string
	AppSecretEnc      string
	TokenEnc          string
	EncodingAESKeyEnc string
	InitializedAt     *time.Time
	CreatedAt         time.Time
	UpdatedAt         time.Time
}
