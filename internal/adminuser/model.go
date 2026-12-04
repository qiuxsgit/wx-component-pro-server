// Package adminuser 管理管理端运维账号。
//
// [重要] 这不是业务用户体系。本服务的定位是微信服务商通道，业务用户与会话签发
// 归下游服务。平台账号只有总管理员和子管理员两个固定角色。
package adminuser

import (
	"errors"
	"fmt"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// MinPasswordLen / MaxPasswordLen 是管理员密码的长度区间。
//
// [重要] 两者数的都是**字节**，不是字符。UTF-8 下一个汉字占 3 字节，所以
// 2 个汉字（6 字节）刚好够下限，25 个汉字（75 字节）会超上限 —— 中文口令
// 是现实选择，改这两个常量或校验时务必记住这条。
//
// 下限 6 只是「防手滑」的兜底，不是强度策略：
// 口令强度由使用者自己把握，不靠这里挡。
//
// 上限 72 不是我们定的偏好，是 bcrypt 的硬约束：`bcrypt.GenerateFromPassword`
// 对超过 72 字节的输入直接返回错误。显式挡在这里，是为了让超限有自己的哨兵，
// 不至于混进 handler 的 default 分支被说成「服务商凭据不对」。
const (
	MinPasswordLen = 6
	MaxPasswordLen = 72
)

// bcryptCost 是 bcrypt 的工作因子。12 在现代硬件上约 200-300ms，
// 对「一个人偶尔登录一次」的场景是合适的上限。
const bcryptCost = 12

// 哨兵错误。
var (
	ErrCannotDisable    = errors.New("不能停用总管理员")
	ErrNotFound         = errors.New("adminuser: 账号不存在")
	ErrUserExists       = errors.New("adminuser: 账号已存在")
	ErrOwnerRequired    = errors.New("请使用现任总管理员账号恢复服务商配置")
	ErrPasswordTooShort = fmt.Errorf("adminuser: 密码至少 %d 字节（一个汉字算 3 字节）", MinPasswordLen)
	ErrPasswordTooLong  = fmt.Errorf("adminuser: 密码最多 %d 字节（一个汉字算 3 字节，即最多 %d 个汉字）",
		MaxPasswordLen, MaxPasswordLen/3)

	// ErrBadCredentials 覆盖「用户不存在」与「密码错误」两种情况。
	// [重要] handler 必须只回这一种失败，不得区分——区分等于给攻击者一个
	// 用户名枚举接口。
	ErrBadCredentials = errors.New("adminuser: 用户名或密码错误")
)

// Role 是平台管理员的固定角色。
type Role string

const (
	RoleOwner Role = "owner"
	RoleAdmin Role = "admin"
)

// User 是一个管理员账号。
type User struct {
	ID             int64
	Username       string
	PasswordHash   string `json:"-"`
	Status         int
	Role           Role
	SessionVersion int64 `json:"-"`
	LastLoginAt    *time.Time
	LastLoginIP    string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// HashPassword 校验长度后用 bcrypt 哈希明文密码。
//
// 上限必须在这里显式挡下，不能留给 bcrypt 自己报：它返回的
// ErrPasswordTooLong 会被下面那层 fmt.Errorf 裹进一个泛化错误，落到 handler
// 的 default 分支变成 500「初始化失败，请检查服务商凭据是否正确」——
// 把人指到一个跟密码毫无关系的地方去查。
func HashPassword(plain string) (string, error) {
	if len(plain) < MinPasswordLen {
		return "", ErrPasswordTooShort
	}
	if len(plain) > MaxPasswordLen {
		return "", ErrPasswordTooLong
	}
	h, err := bcrypt.GenerateFromPassword([]byte(plain), bcryptCost)
	if err != nil {
		// err 不带明文（bcrypt 只报长度超限之类），可以包装。
		return "", fmt.Errorf("adminuser.HashPassword: %w", err)
	}
	return string(h), nil
}

// VerifyPassword 校验明文是否匹配哈希。任何失败（不匹配、哈希损坏）都返回
// ErrBadCredentials，让调用方只有一条失败路径。
func VerifyPassword(hash, plain string) error {
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(plain)); err != nil {
		return ErrBadCredentials
	}
	return nil
}
