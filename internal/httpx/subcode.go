package httpx

// 具体子码。subCode 是 5 位：前三位等于信封 code，后两位是序号。
//
// 后两位为 00 的通用码（40000、40100、50000……）不在这里定义：ErrorL 与 Fail
// 按 code*100 自动填。这里只放「同一个 code 下需要区分的具体原因」，
// 并且是全仓唯一定义处 —— 两个包各自起一个 40907 的事不能发生。
// 设计见 docs/superpowers/specs/2026-12-03-multi-tenant-design.md §3。
const (
	SubCaptchaInvalid           = 40001 // 图形验证码错误或已过期
	SubSMSCodeInvalid           = 40002 // 短信验证码错误或已过期
	SubAuthStateInvalid         = 40003 // 授权链接已失效（state 无效、过期或不属于本租户）
	SubPermissionNotGrantable   = 40004 // 权限点超出该角色的授予上限
	SubWechatAPIError           = 40005 // 微信接口返回错误，message 带 errcode 与 errmsg
	SubNotMiniProgram           = 40006 // 该授权方不是小程序
	SubTenantIdentifierInvalid  = 40007 // 工作空间标识无效
	SubTenantRemarkInvalid      = 40008 // 工作空间备注过长
	SubPhoneVerificationExpired = 40009 // 换号的当前手机号验证已失效

	SubNotLoggedIn    = 40101 // 未登录或会话已过期
	SubBadCredentials = 40102 // 用户名、手机号或密码错误

	SubForbidden       = 40301 // 没有权限
	SubTenantDisabled  = 40302 // 租户已停用
	SubAccountDisabled = 40303 // 账号已停用
	SubNotInitialized  = 40304 // 系统尚未初始化

	SubNotFound = 40401 // 资源不存在（含其他租户的资源，刻意不区分）

	SubTenantQuotaExceeded    = 40901 // 已达到可创建租户数上限
	SubTenantHasAuthorizers   = 40902 // 租户名下仍有授权方，不能注销
	SubOwnerCannotLeave       = 40903 // owner 不能退出租户
	SubInvitationClosed       = 40904 // 邀请已过期或已处理
	SubAlreadyMember          = 40905 // 该手机号已是本租户成员
	SubInvitationPending      = 40906 // 该手机号已有待处理的邀请
	SubAuthorizerOwnedByOther = 40907 // 授权方已被其他租户管理
	SubCannotDisableAdminUser = 40908 // 不能停用总管理员
	SubTicketNotReady         = 40909 // 尚未收到 component_verify_ticket
	SubNeedReauth             = 40910 // 本地缺少 refresh_token，需商户重新授权
	SubNoTrialVersion         = 40911 // 没有可提审的体验版
	SubAuditInProgress        = 40912 // 已有进行中的审核
	SubNoAuditing             = 40913 // 当前没有进行中的审核
	SubNoApprovedVersion      = 40914 // 没有审核通过待发布的版本
	SubReplayUnavailable      = 40915 // 该流水无法重放
	SubPhoneAlreadyRegistered = 40916 // 手机号已注册
	SubTenantIdentifierTaken  = 40917 // 工作空间标识已占用
	SubAIAgentChanged         = 40918 // 启用的 Agent 已变更
	SubAIConfigInUse          = 40919 // AI 配置仍在使用
	SubAIConfigUpgraded       = 40920 // AI 配置已升级
	SubMCPTokenChanged        = 40921 // 平台 MCP 令牌已变更

	SubTooManyRequests        = 42901 // 请求过于频繁
	SubSMSTooFrequent         = 42902 // 短信发送过于频繁
	SubSMSDailyQuotaExhausted = 42903 // 今日短信额度已用完
	SubPasswordLocked         = 42904 // 密码错误次数过多，已锁定

	SubMessageResultUnknown = 50203 // 微信写请求结果未知，禁止自动重试
	SubOAIPDenied           = 50202 // 微信拒绝服务商出口 IP
	SubOAInvalidIdentity    = 50201 // 微信网页授权身份不完整或不一致
)

// allSubCodes 供 subcode_test.go 校验自洽性。新增常量必须同时加到这里。
var allSubCodes = []int{
	SubCaptchaInvalid, SubSMSCodeInvalid, SubAuthStateInvalid, SubPermissionNotGrantable,
	SubWechatAPIError, SubNotMiniProgram, SubTenantIdentifierInvalid, SubTenantRemarkInvalid, SubPhoneVerificationExpired,
	SubNotLoggedIn, SubBadCredentials,
	SubForbidden, SubTenantDisabled, SubAccountDisabled, SubNotInitialized,
	SubNotFound,
	SubTenantQuotaExceeded, SubTenantHasAuthorizers, SubOwnerCannotLeave, SubInvitationClosed,
	SubAlreadyMember, SubInvitationPending, SubAuthorizerOwnedByOther, SubCannotDisableAdminUser,
	SubTicketNotReady, SubNeedReauth, SubNoTrialVersion, SubAuditInProgress, SubNoAuditing,
	SubNoApprovedVersion, SubReplayUnavailable, SubPhoneAlreadyRegistered, SubTenantIdentifierTaken,
	SubAIAgentChanged, SubAIConfigInUse, SubAIConfigUpgraded, SubMCPTokenChanged,
	SubTooManyRequests, SubSMSTooFrequent, SubSMSDailyQuotaExhausted, SubPasswordLocked,
	SubOAInvalidIdentity, SubOAIPDenied, SubMessageResultUnknown,
}
