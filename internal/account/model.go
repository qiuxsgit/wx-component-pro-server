// Package account 管理租户侧的全局账号（手机号身份）。
//
// 与平台侧 adminuser 是两套身份：这里的账号可以属于多个租户，
// 角色记在 tenant_member 上，账号本身没有角色。
package account

import (
	"errors"
	"regexp"
	"time"
)

// Status 是账号状态。停用后所有租户里都登录不了。
type Status int8

const (
	StatusDisabled Status = 0
	StatusActive   Status = 1
)

var (
	ErrNotFound          = errors.New("account: 账号不存在")
	ErrPhoneExists       = errors.New("account: 手机号已注册")
	ErrCredentialChanged = errors.New("account: 账号身份已变化")
)

// Account 是一个租户侧账号。PasswordHash 只出现在本包与库里，绝不进响应体。
type Account struct {
	ID           int64
	Phone        string
	Nickname     string
	PasswordHash string
	// TenantQuota 为 nil 时用 platform_setting 的全局值。
	TenantQuota    *int
	SessionVersion int64
	Status         Status
	LastLoginAt    *time.Time
	LastLoginIP    string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// HasPassword 报告账号是否设过密码。没设过的账号只能用短信验证码登录。
func (a *Account) HasPassword() bool { return a.PasswordHash != "" }

var phonePattern = regexp.MustCompile(`^1[3-9]\d{9}$`)

// ValidPhone 只接受中国大陆 11 位手机号。入库前不做任何格式变换。
func ValidPhone(s string) bool { return phonePattern.MatchString(s) }

// MaskPhone 把手机号打码成 138****0000，供审计快照与日志使用。
// 不合法的输入整串打码，绝不原样返回。
func MaskPhone(s string) string {
	if !ValidPhone(s) {
		return "****"
	}
	return s[:3] + "****" + s[7:]
}
