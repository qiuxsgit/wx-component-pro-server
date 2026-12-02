package authorizer

import "time"

// 授权状态。
const (
	AuthStatusUnauthorized int8 = 0
	AuthStatusAuthorized   int8 = 1
)

// Profile 是授权方的账号信息。
//
// FuncIDs 与 RawInfo 落 JSON 列：权限集只按 appid 整取，从没有按 func_id 反查的需求；
// RawInfo 存微信返回的原文快照，微信加字段时无需改 DDL。
type Profile struct {
	ID             int64
	AppID          string
	AccountType    int8
	NickName       string
	HeadImg        string
	UserName       string
	Alias          string
	PrincipalName  string
	ServiceType    int8
	VerifyType     int8
	FuncIDs        []int
	RawInfo        []byte
	AuthStatus     int8
	AuthorizedAt   *time.Time
	UnauthorizedAt *time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
}
