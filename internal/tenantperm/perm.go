// Package tenantperm 定义租户内的角色、权限点清单与授予上限。纯逻辑，不碰库。
//
// 清单写死在代码里。新增权限点 = 在 catalog 里加一项，并在发版附带的 SQL 里
// 决定存量租户要不要获得它 —— 存量租户的权限是建租户时复制下来的，
// 改这里的默认值不会影响它们。设计见 docs/superpowers/specs/2026-12-03-multi-tenant-design.md §2。
package tenantperm

import (
	"errors"
	"fmt"
)

// Role 是成员在某个租户里的角色。数值与 tenant_member.role 列一致。
type Role int8

// 角色常量。数值越小权限越大：授予上限的比较依赖这个顺序。
const (
	RoleOwner Role = 1
	RoleAdmin Role = 2
	RoleUser  Role = 3
)

func (r Role) String() string {
	switch r {
	case RoleOwner:
		return "owner"
	case RoleAdmin:
		return "admin"
	case RoleUser:
		return "user"
	default:
		return fmt.Sprintf("Role(%d)", int8(r))
	}
}

// Valid 报告 r 是否是三种角色之一。
func (r Role) Valid() bool { return r == RoleOwner || r == RoleAdmin || r == RoleUser }

// Configurable 报告该角色的权限是否走 tenant_role_permission 配置。owner 恒拥有全部权限。
func (r Role) Configurable() bool { return r == RoleAdmin || r == RoleUser }

// ParseRole 解析接口里的角色字符串，只认小写。
func ParseRole(s string) (Role, bool) {
	switch s {
	case "owner":
		return RoleOwner, true
	case "admin":
		return RoleAdmin, true
	case "user":
		return RoleUser, true
	default:
		return 0, false
	}
}

// Key 是权限点编码，落库在 tenant_role_permission.permission_key。
type Key string

// 可配置的权限点。owner 专属操作（转让、注销、改权限、管 admin、改角色）不在此列。
const (
	ProjectRead             Key = "project.read"
	ProjectEdit             Key = "project.edit"
	ProjectCreate           Key = "project.create"
	ProjectAssign           Key = "project.assign"
	TenantUpdate            Key = "tenant.update"
	MemberManage            Key = "member.manage"
	MemberAssign            Key = "member.assign"
	AuthorizerAuthorize     Key = "authorizer.authorize"
	MPRegistrationManage    Key = "mp.registration.manage"
	AuthorizerUnbind        Key = "authorizer.unbind"
	OpenAccountManage       Key = "open_account.manage"
	AccessKeyManage         Key = "access_key.manage"
	OplogView               Key = "oplog.view"
	MPUsersView             Key = "mp.users.view"
	MPAnalyticsView         Key = "mp.analytics.view"
	MPAdRevenueView         Key = "mp.ad_revenue.view"
	MPCodeCommit            Key = "mp.code.commit"
	MPPrivacyManage         Key = "mp.privacy.manage"
	MPProfileManage         Key = "mp.profile.manage"
	MPCategoryManage        Key = "mp.category.manage"
	MPFilingManage          Key = "mp.filing.manage"
	MPSubscribeManage       Key = "mp.subscribe.manage"
	MPSubscribeSend         Key = "mp.subscribe.send"
	OASubscribeManage       Key = "oa.subscribe.manage"
	OASubscribeSend         Key = "oa.subscribe.send"
	OATemplateManage        Key = "oa.template.manage"
	OATemplateSend          Key = "oa.template.send"
	MPMaterialView          Key = "mp.material.view"
	MPMaterialDelete        Key = "mp.material.delete"
	MPAudit                 Key = "mp.audit"
	MPRelease               Key = "mp.release"
	DispatchManage          Key = "dispatch.manage"
	TokenRefresh            Key = "token.refresh"
	OfficialProfileManage   Key = "oa.profile.manage"
	OfficialContentManage   Key = "oa.content.manage"
	OfficialPublish         Key = "oa.publish"
	OfficialMassSend        Key = "oa.mass.send"
	OfficialPublishDelete   Key = "oa.publish.delete"
	OfficialFansView        Key = "oa.fans.view"
	OfficialFansManage      Key = "oa.fans.manage"
	OfficialAnalyticsView   Key = "oa.analytics.view"
	OfficialMenuManage      Key = "oa.menu.manage"
	OfficialMenuPublish     Key = "oa.menu.publish"
	OfficialReplyManage     Key = "oa.reply.manage"
	OfficialAccessKeyManage Key = "oa.access_key.manage"

	OfficialMiniProgramManage Key = "oa.miniprogram.manage"
)

// 沿用平台操作日志的历史动作名，租户不能授予这些权限。
const (
	MPDomain  Key = "mp.domain"
	MPPrivacy Key = "mp.privacy"
)

// 哨兵错误。Normalize 返回的错误用 %w 包装它们，并带上出问题的 key。
var (
	ErrRoleNotConfigurable = errors.New("tenantperm: 只有 admin 与 user 的权限可以配置")
	ErrUnknownKey          = errors.New("tenantperm: 未知的权限点")
	ErrNotGrantable        = errors.New("tenantperm: 权限点超出该角色的授予上限")
)

// Permission 是清单里的一项。
type Permission struct {
	Key  Key
	Name string
	// Ceiling 是最多能授予到哪个角色：RoleAdmin = 只能给 admin；RoleUser = admin、user 都能给。
	Ceiling      Role
	DefaultAdmin bool
	DefaultUser  bool
}

// catalog 的顺序就是接口返回与落库的顺序。上限为 admin 的都与「管人、管归属」有关，
// user 永远拿不到，所以 user 没有办法给自己提权。
var catalog = []Permission{
	{ProjectRead, "查看已分配的项目和资料", RoleUser, false, false},
	{ProjectEdit, "编辑项目和资料", RoleUser, false, false},
	{ProjectCreate, "创建项目", RoleAdmin, false, false},
	{ProjectAssign, "分配项目成员", RoleAdmin, false, false},
	{TenantUpdate, "修改租户资料", RoleAdmin, true, false},
	{MemberManage, "邀请或移除 user、撤回邀请", RoleAdmin, true, false},
	{MemberAssign, "给 user 分配授权方", RoleAdmin, true, false},
	{AuthorizerAuthorize, "添加微信账号、重新授权和同步资料", RoleAdmin, true, false},
	{MPRegistrationManage, "注册小程序", RoleAdmin, false, false},
	{AuthorizerUnbind, "解除授权方的归属", RoleAdmin, true, false},
	{OpenAccountManage, "注册、绑定和核实开放平台账号", RoleAdmin, false, false},
	{AccessKeyManage, "管理工作空间访问密钥", RoleAdmin, false, false},
	{OfficialAccessKeyManage, "管理公众号开放接口访问密钥", RoleAdmin, false, false},
	{OplogView, "查看本租户的操作日志", RoleAdmin, true, false},
	{MPUsersView, "查看小程序用户", RoleUser, false, false},
	{MPAnalyticsView, "查看小程序访问分析", RoleUser, false, false},
	{MPAdRevenueView, "查看小程序广告收益", RoleUser, false, false},
	{MPCodeCommit, "选模板提交代码", RoleUser, true, true},
	{MPProfileManage, "管理小程序基本信息", RoleUser, true, false},
	{MPPrivacyManage, "管理小程序隐私保护指引", RoleUser, true, false},
	{MPCategoryManage, "管理小程序服务类目和资质", RoleUser, true, false},
	{MPFilingManage, "办理小程序认证和备案", RoleUser, false, false},
	{MPSubscribeManage, "管理订阅消息模板", RoleUser, false, false},
	{MPSubscribeSend, "发送订阅消息", RoleUser, false, false},
	{OASubscribeManage, "管理订阅通知模板", RoleUser, false, false},
	{OASubscribeSend, "发送订阅通知", RoleUser, false, false},
	{OATemplateManage, "管理模板消息", RoleUser, false, false},
	{OATemplateSend, "发送模板消息", RoleUser, false, false},
	{MPMaterialView, "查看和复用认证备案资料", RoleUser, false, false},
	{MPMaterialDelete, "删除认证备案资料", RoleAdmin, false, false},
	{MPAudit, "提审、撤回审核、与微信校准", RoleUser, true, true},
	{MPRelease, "发布、回退线上版本", RoleUser, true, false},
	{DispatchManage, "事件下推的地址、开关、签名密钥", RoleUser, true, false},
	{TokenRefresh, "手动刷新授权方令牌", RoleUser, true, false},
	{OfficialProfileManage, "管理公众号基本信息", RoleUser, true, false},
	{OfficialContentManage, "管理公众号素材和草稿", RoleUser, true, false},
	{OfficialMiniProgramManage, "小程序关联管理", RoleUser, true, false},
	{OfficialMenuManage, "管理公众号菜单草稿", RoleUser, true, false},
	{OfficialMenuPublish, "发布和下线公众号菜单", RoleUser, true, false},
	{OfficialReplyManage, "管理公众号自动回复", RoleUser, true, false},
	{OfficialPublish, "发布公众号图文", RoleUser, true, false},
	{OfficialMassSend, "图文群发", RoleUser, false, false},
	{OfficialPublishDelete, "图文删除", RoleUser, false, false},
	{OfficialFansView, "粉丝查看", RoleUser, false, false},
	{OfficialFansManage, "粉丝管理", RoleUser, false, false},
	{OfficialAnalyticsView, "数据分析", RoleUser, false, false},
}

var byKey = func() map[Key]int {
	m := make(map[Key]int, len(catalog))
	for i, p := range catalog {
		m[p.Key] = i
	}
	return m
}()

// Catalog 返回清单副本，调用方改了也不影响这里。
func Catalog() []Permission {
	out := make([]Permission, len(catalog))
	copy(out, catalog)
	return out
}

// Lookup 按 key 取清单项。
func Lookup(k Key) (Permission, bool) {
	i, ok := byKey[k]
	if !ok {
		return Permission{}, false
	}
	return catalog[i], true
}

// Grantable 报告权限点 k 能否配置给角色 r。owner 不走配置，恒为 false。
func Grantable(k Key, r Role) bool {
	p, ok := Lookup(k)
	return ok && r.Configurable() && r <= p.Ceiling
}

// Defaults 返回建租户时写给角色 r 的默认权限，按清单顺序。owner 返回 nil。
func Defaults(r Role) []Key {
	if !r.Configurable() {
		return nil
	}
	var out []Key
	for _, p := range catalog {
		if (r == RoleAdmin && p.DefaultAdmin) || (r == RoleUser && p.DefaultUser) {
			out = append(out, p.Key)
		}
	}
	return out
}

// Normalize 校验一组要配置给角色 r 的权限点：去重、按清单顺序排列。
// 已下线的权限可随老表单回传，其余未知或超出上限的权限会整组拒绝。
// 空输入合法，表示收回该角色全部可配置权限。
func Normalize(r Role, keys []Key) ([]Key, error) {
	if !r.Configurable() {
		return nil, fmt.Errorf("%w: %s", ErrRoleNotConfigurable, r)
	}
	want := make(map[Key]bool, len(keys))
	for _, k := range keys {
		if k == "callback.view" || k == "callback.replay" || k == MPDomain || k == MPPrivacy {
			continue
		}
		if _, ok := byKey[k]; !ok {
			return nil, fmt.Errorf("%w: %s", ErrUnknownKey, k)
		}
		if !Grantable(k, r) {
			return nil, fmt.Errorf("%w: %s 不能授予 %s", ErrNotGrantable, k, r)
		}
		want[k] = true
	}
	if want[MPMaterialDelete] && !want[MPMaterialView] {
		return nil, fmt.Errorf("%w: 删除认证备案资料需同时授予查看权限", ErrNotGrantable)
	}
	out := make([]Key, 0, len(want))
	for _, p := range catalog {
		if want[p.Key] {
			out = append(out, p.Key)
		}
	}
	return out, nil
}
