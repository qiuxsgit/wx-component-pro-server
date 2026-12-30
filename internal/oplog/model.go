// Package oplog 记录已认证账号执行的操作。
package oplog

import "time"

const (
	ActorPlatform  = 1
	ActorTenant    = 2
	ActorAccessKey = 3

	ResultFailure = 0
	ResultSuccess = 1
)

// 没有对应权限点的操作使用固定动作名。
const (
	ActionPlatformDomainChange              = "platform.domain.change"
	ActionPlatformDomainPublish             = "platform.domain.publish"
	ActionPlatformOwnershipMove             = "platform.ownership.move"
	ActionPlatformReconcile                 = "platform.reconcile"
	ActionPlatformTemplateAdd               = "platform.template.add"
	ActionPlatformTemplateDelete            = "platform.template.delete"
	ActionPlatformTemplateVisibility        = "platform.template.visibility"
	ActionPlatformTemplateProjectCreate     = "platform.template-project.create"
	ActionPlatformTemplateProjectVisibility = "platform.template-project.visibility"
	ActionPlatformTemplateAssign            = "platform.template.assign"
	ActionPlatformTemplateImportResolve     = "platform.template-import.resolve"
	ActionPlatformTemplateImportClose       = "platform.template-import.close"
	ActionPlatformComponentTokenRefresh     = "platform.component-token.refresh"
	ActionPlatformCallbackReplay            = "callback.replay"
	ActionPlatformTenantCreate              = "platform.tenant.create"
	ActionPlatformTenantStatus              = "platform.tenant.status"
	ActionPlatformTenantDeveloperMode       = "platform.tenant.developer_mode"
	ActionPlatformAccountUpdate             = "platform.account.update"
	ActionPlatformAccountPhoneView          = "platform.account.phone.view"
	ActionSMSProvidersUpdate                = "platform.sms_providers.update"
	ActionOfficialAIModelUpdate             = "platform.ai-model.update"
	ActionOfficialAIPriceUpdate             = "platform.ai-model-price.update"
	ActionOfficialAICreditUpdate            = "platform.ai-credit.update"
	ActionOfficialAIPromptUpdate            = "platform.ai-agent.prompt.update"
	ActionAIAgentUpdate                     = "platform.ai-agent.update"
	ActionMCPTokenIssue                     = "platform.mcp-token.issue"
	ActionMCPTokenRevoke                    = "platform.mcp-token.revoke"
	ActionAIProviderUpdate                  = "platform.ai-provider.update"
	ActionPlatformSettingsUpdate            = "platform.settings.update"
	ActionPublicSiteUpdate                  = "platform.public_site.update"
	ActionPublicCaseCreate                  = "platform.public_site.case.create"
	ActionPublicCaseEdit                    = "platform.public_site.case.edit"
	ActionPublicCasePublish                 = "platform.public_site.case.publish"
	ActionPublicCaseOrder                   = "platform.public_site.case.order"
	ActionPlatformAdminCreate               = "platform.admin.create"
	ActionPlatformAdminUpdate               = "platform.admin.update"
	ActionAccountPassword                   = "account.password"
	ActionAccountPhone                      = "account.phone"
	ActionAccountNickname                   = "account.nickname"
	ActionAccountRegister                   = "account.register"
	ActionTenantCreate                      = "tenant.create"
	ActionTenantTransfer                    = "tenant.transfer"
	ActionTenantDelete                      = "tenant.delete"
	ActionTenantLeave                       = "tenant.leave"
	ActionMemberRoleUpdate                  = "member.role.update"
	ActionInvitationAccept                  = "invitation.accept"
	ActionInvitationDecline                 = "invitation.decline"
	ActionRolePermissionsUpdate             = "role.permissions.update"
	ActionOpenAccountDelete                 = "open_account.delete"
	ActionOpenAccountRename                 = "open_account.rename"
	ActionOpenAccountRefresh                = "open_account.refresh"
	ActionOpenAccountCreate                 = "open_account.create"
	ActionOpenAccountBind                   = "open_account.bind"
	ActionOpenAccountUnbind                 = "open_account.unbind"
)

// Actor 保存操作人快照。Name 为平台用户名或已脱敏的租户侧手机号。
type Actor struct {
	Type int
	ID   int64
	Name string
}

// Target 是操作发生时的目标，平台级操作的 TenantID 可以为空。
type Target struct {
	TenantID *int64
	AppID    string
}

type Record struct {
	ID        int64
	Actor     Actor
	Target    Target
	Action    string
	Detail    map[string]any
	Result    int
	ErrorCode int
	RequestID string
	IP        string
	CreatedAt time.Time
}

// Filter 的可选筛选字段为零值时忽略，From 和 To 均含边界。
type Filter struct {
	ActorType int
	ActorID   int64
	AppID     string
	From      time.Time
	To        time.Time
	Limit     int
	Offset    int
}
