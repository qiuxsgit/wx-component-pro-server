// Package tenant 是租户、成员与角色权限的数据访问。
//
// 权限判定（谁能做什么）不在这里：判定规则在 tenantperm，判定链在 P3 的 API 层。
// 这里只保证落库的事实互相一致 —— 例如建租户时 tenant、owner 成员行、
// 两个角色的默认权限在同一个事务里写入。
package tenant

import (
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

// Status 是租户状态。
type Status int8

const (
	StatusDisabled Status = 0
	StatusActive   Status = 1
	// StatusDeleted 是注销。注销的租户对一切读取都等同于不存在，只保留行供审计关联。
	StatusDeleted Status = 2
)

// MaxNameLen 是租户名的字符数上限，与 tenant.name VARCHAR(64) 对齐（MySQL 按字符计）。
const MaxNameLen = 64
const MaxIdentifierLen = 64
const MaxRemarkLen = 500

var identifierPattern = regexp.MustCompile(`^[A-Za-z0-9_-]*$`)

var (
	ErrNotFound          = errors.New("tenant: 租户不存在")
	ErrDisabled          = errors.New("工作空间已停用")
	ErrNotMember         = errors.New("tenant: 不是该租户成员")
	ErrQuotaExceeded     = errors.New("tenant: 已达到可创建租户数上限")
	ErrInvalidName       = errors.New("tenant: 租户名须为 1..64 个字符")
	ErrInvalidIdentifier = errors.New("工作空间标识限 64 个英文字母、数字、短横线或下划线")
	ErrInvalidRemark     = errors.New("备注最多 500 个字符")
	ErrIdentifierTaken   = errors.New("这个标识已被使用，请换一个或留空自动生成")
)

// NormalizeName 去掉首尾空白并校验长度。
func NormalizeName(s string) (string, error) {
	s = strings.TrimSpace(s)
	if n := utf8.RuneCountInString(s); n == 0 || n > MaxNameLen {
		return "", ErrInvalidName
	}
	return s, nil
}

func normalizeMetadata(identifier, remark string) (string, string, error) {
	identifier = strings.TrimSpace(identifier)
	remark = strings.TrimSpace(remark)
	if len(identifier) > MaxIdentifierLen || !identifierPattern.MatchString(identifier) {
		return "", "", ErrInvalidIdentifier
	}
	if utf8.RuneCountInString(remark) > MaxRemarkLen {
		return "", "", ErrInvalidRemark
	}
	return identifier, remark, nil
}

// Tenant 是一个租户。
type Tenant struct {
	ID             int64
	Name           string
	Identifier     string
	Remark         string
	OwnerAccountID int64
	// CreatorAccountID 为 nil 表示平台代建，不占任何人的创建额度。
	CreatorAccountID *int64
	DeveloperMode    bool
	Status           Status
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// Member 是租户成员，Phone 取自 account 表。
type Member struct {
	TenantID  int64
	AccountID int64
	Phone     string
	Role      tenantperm.Role
	CreatedAt time.Time
}

// Membership 是「我加入的某个租户，以及我在里面的角色」。
type Membership struct {
	Tenant Tenant
	Role   tenantperm.Role
}

// CreateParams 是建租户的参数。
type CreateParams struct {
	Name           string
	Identifier     string
	Remark         string
	OwnerAccountID int64
	// SelfServiceQuota 非 nil 表示用户自助创建：creator_account_id = OwnerAccountID，
	// 并要求该账号已创建且未注销的租户数小于此值。
	// nil 表示平台代建：creator_account_id 为 NULL，不校验额度。
	SelfServiceQuota *int
}

// InvitationStatus 是手机号邀请的处理状态。过期由 ExpiresAt 判定。
type InvitationStatus int8

const (
	InvitationPending InvitationStatus = iota
	InvitationAccepted
	InvitationDeclined
	InvitationRevoked
)

type Invitation struct {
	ID               int64
	TenantID         int64
	TenantName       string
	Phone            string
	Role             tenantperm.Role
	InviterAccountID int64
	Status           InvitationStatus
	ExpiresAt        time.Time
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

var (
	ErrOwnerCannotLeave     = errors.New("tenant: owner 不能退出租户")
	ErrInvitationClosed     = errors.New("tenant: 邀请已处理或已过期")
	ErrAlreadyMember        = errors.New("tenant: 该手机号已是租户成员")
	ErrInvitationPending    = errors.New("tenant: 该手机号已有待处理邀请")
	ErrTenantHasAuthorizers = errors.New("tenant: 名下仍有授权方")
	ErrForbidden            = errors.New("tenant: 没有权限")
	ErrInvalidAssignment    = errors.New("tenant: 分配目标必须是 user 且授权方须属于本租户")
)
