// Package userapi 注册租户侧账号与租户接口。
package userapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/aicredit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/analytics"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authflow"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/captcha"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/imagejob"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpregistration"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaclient"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/openaccount"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/projectmcp"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/sms"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tokenaudit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
	"github.com/gin-gonic/gin"
)

type AccountStore interface {
	GetByID(context.Context, int64) (*account.Account, error)
	GetByPhone(context.Context, string) (*account.Account, error)
	Create(context.Context, string, string, string) (*account.Account, error)
	UpdatePassword(context.Context, *account.Account, string) error
	UpdatePhone(context.Context, *account.Account, string) error
	UpdateNickname(context.Context, int64, string) error
	TouchLogin(context.Context, int64, string) error
}

type TenantStore interface {
	Create(context.Context, tenant.CreateParams) (*tenant.Tenant, error)
	ListMemberships(context.Context, int64) ([]tenant.Membership, error)
}

type SettingStore interface {
	TenantQuotaDefault(context.Context) (int, error)
}

type SMSCodes interface {
	Send(ctx context.Context, phone, scene, ip string) error
	Verify(ctx context.Context, phone, scene, code string) error
}

type Deps struct {
	OAMessages   *oaclient.Client
	MPDev        func(context.Context) (*mpdev.Service, error)
	MPLogin      openaccount.MPLoginStore
	Code2Session func(context.Context, string, string) (*wxopen.SessionResult, error)
	Analytics    *analytics.Service
	UnionIDs     UnionIDService
	OAUnionID    OAUnionIDClient
	OpenAccounts OpenAccountService
	OpenGroups   OpenAccountStore
	MCP          projectmcp.Services
	OA           OAIntegration
	Projects     *project.Store
	AccessKeys   AccessKeyStore
	KeyBox       *secretbox.Box
	KeyTokens    interface {
		Token(context.Context, string) (string, error)
	}
	TokenAudit tokenaudit.Recorder

	Registration       RegistrationService
	RegistrationBridge *mpregistration.Bridge

	TemplatePolicies adminapi.TemplatePolicies
	Claims           ClaimStore
	AuthFlow         AuthorizationFlow
	RedirectHosts    func(context.Context) ([]string, error)
	PublicOrigins    func(context.Context) ([]string, error)
	Authorizers      adminapi.TenantAuthorizers
	Profiles         TenantProfileStore
	Management       ManagementStore
	Ownership        OwnershipStore
	Oplog            LogStore
	Accounts         AccountStore
	Tenants          TenantStore
	Settings         SettingStore
	Cache            cache.Cache
	Captcha          captcha.Verifier
	SMS              SMSCodes
	Sessions         *usersession.Store
	Logger           *slog.Logger

	OfficialAI          func(context.Context, oaedit.AgentRole) (oaedit.AgentRuntime, error)
	OfficialAIAvailable func(context.Context) (bool, error)
	ImageJobs           *imagejob.Service
	OfficialAICredits   *aicredit.Service
	WorkspaceCredits    WorkspaceCreditReader
}

type API struct {
	routes     []routeSpec
	oaRoutes   *gin.Engine
	deps       Deps
	resetSlots chan struct{}
}

func New(d Deps) *API {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	return &API{deps: d, resetSlots: make(chan struct{}, 16)}
}

// Register exposes account and tenant entry points under /api/v1.
func (a *API) Register(g *gin.RouterGroup) {
	g.Use(func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Next()
	})

	a.reg(g, "GET", "/auth/captcha", PermCustom, "", a.challenge)
	a.reg(g, "POST", "/auth/sms-code", PermCustom, skipAuthAudit, a.sendCode)
	a.reg(g, "POST", "/auth/register", PermCustom, oplog.ActionAccountRegister, a.registerAccount)
	a.reg(g, "POST", "/auth/login/sms", PermCustom, skipAuthAudit, a.loginSMS)
	a.reg(g, "POST", "/auth/login/password", PermCustom, skipAuthAudit, a.loginPassword)
	a.reg(g, "POST", "/auth/password", PermCustom, oplog.ActionAccountPassword, a.resetPassword)
	a.reg(g.Group("", a.requireUser), "POST", "/auth/logout", PermMember, skipAuthAudit, a.logout)
	a.reg(g.Group("", a.requirePublicOrigin, a.requireUser), "GET", "/auth/site-session", PermMember, "", a.siteSession)

	protected := g.Group("", a.requireUser, a.renewCookie)
	a.reg(protected, "PUT", "/auth/nickname", PermMember, oplog.ActionAccountNickname, a.updateNickname)
	a.reg(protected, "POST", "/auth/phone/sms-code", PermMember, skipAuthAudit, a.sendPhoneCode)
	a.reg(protected, "POST", "/auth/phone/verify", PermMember, skipAuthAudit, a.verifyCurrentPhone)
	a.reg(g.Group("", a.requireUser), "PUT", "/auth/phone", PermMember, oplog.ActionAccountPhone, a.changePhone)
	a.registerScan(g, protected)
	a.registerMiniProgramRegistration(g, protected)
	a.registerOA(g, protected)
	a.registerTenantRoutes(protected)
	a.registerAccessKeys(g, protected)
	a.registerProjects(protected)
	a.registerProjectTokens(protected)
	a.registerWorkspaceCredits(protected)
	a.registerAnalytics(protected)
	a.registerAuthorizers(protected)
	a.registerOpenAccounts(protected)
}

var (
	errDisabled  = errors.New("userapi: 账号已停用")
	errLocked    = errors.New("userapi: 密码尝试已锁定")
	errLoginBusy = errors.New("userapi: 密码验证正在进行")
)

func fail(c *gin.Context, err error) {
	switch {
	case errors.Is(err, tenant.ErrKeyAccount):
		httpx.ErrorL(c, 400, tenant.ErrKeyAccount.Error())
	case errors.Is(err, tenant.ErrKeyConflict):
		httpx.ErrorL(c, 409, tenant.ErrKeyConflict.Error())
	case errors.Is(err, captcha.ErrInvalid):
		httpx.ErrorS(c, httpx.SubCaptchaInvalid, "图形验证码错误或已过期")
	case errors.Is(err, sms.ErrTooFrequent):
		httpx.ErrorS(c, httpx.SubSMSTooFrequent, "短信发送过于频繁，请稍后再试")
	case errors.Is(err, sms.ErrDailyQuota):
		httpx.ErrorS(c, httpx.SubSMSDailyQuotaExhausted, "今日短信额度已用完")
	case errors.Is(err, sms.ErrInvalidCode):
		httpx.ErrorS(c, httpx.SubSMSCodeInvalid, "短信验证码错误或已过期")
	case errors.Is(err, adminuser.ErrBadCredentials):
		httpx.ErrorS(c, httpx.SubBadCredentials, "手机号或密码错误")
	case errors.Is(err, errLocked):
		httpx.ErrorS(c, httpx.SubPasswordLocked, "密码错误次数过多，请稍后再试")
	case errors.Is(err, errLoginBusy):
		httpx.ErrorS(c, httpx.SubTooManyRequests, "请求过于频繁，请稍后再试")
	case errors.Is(err, errDisabled):
		httpx.ErrorS(c, httpx.SubAccountDisabled, "账号已停用")
	case errors.Is(err, usersession.ErrNoSession):
		httpx.ErrorS(c, httpx.SubNotLoggedIn, "未登录或登录已失效")
	case errors.Is(err, authflow.ErrInvalidRedirect):
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
	case errors.Is(err, authflow.ErrInvalidState):
		httpx.ErrorS(c, httpx.SubAuthStateInvalid, err.Error())
	case errors.Is(err, authorizer.ErrOwnedByOther), errors.Is(err, authorizer.ErrFilingActive):
		httpx.ErrorS(c, httpx.SubAuthorizerOwnedByOther, "该账号已被其他租户管理，请联系平台")
	case errors.Is(err, authorizer.ErrNotFound), errors.Is(err, tenant.ErrNotFound), errors.Is(err, tenant.ErrNotMember):
		httpx.ErrorS(c, httpx.SubNotFound, "资源不存在")
	case errors.Is(err, authorizer.ErrRegistrationScope):
		httpx.ErrorS(c, httpx.SubForbidden, "请重新核对小程序授权、工作空间和办理权限")
	case errors.Is(err, tenant.ErrForbidden):
		httpx.ErrorS(c, httpx.SubForbidden, "没有权限")
	case errors.Is(err, tenant.ErrDisabled):
		httpx.ErrorS(c, httpx.SubTenantDisabled, err.Error())
	case errors.Is(err, errTenantDisabled), errors.Is(err, authorizer.ErrTenantDisabled):
		httpx.ErrorS(c, httpx.SubTenantDisabled, "租户已停用")
	case errors.Is(err, tenant.ErrTenantHasAuthorizers):
		httpx.ErrorS(c, httpx.SubTenantHasAuthorizers, "租户名下仍有授权方")
	case errors.Is(err, tenant.ErrOwnerCannotLeave):
		httpx.ErrorS(c, httpx.SubOwnerCannotLeave, "owner 不能退出租户")
	case errors.Is(err, tenant.ErrInvitationClosed):
		httpx.ErrorS(c, httpx.SubInvitationClosed, "邀请已处理或已过期")
	case errors.Is(err, tenant.ErrAlreadyMember):
		httpx.ErrorS(c, httpx.SubAlreadyMember, "已是本租户成员")
	case errors.Is(err, tenant.ErrInvitationPending):
		httpx.ErrorS(c, httpx.SubInvitationPending, "已有待处理邀请")
	case errors.Is(err, tenantperm.ErrUnknownKey), errors.Is(err, tenantperm.ErrNotGrantable):
		httpx.ErrorS(c, httpx.SubPermissionNotGrantable, "权限项无效或超出授予上限")
	case errors.Is(err, tenant.ErrInvalidAssignment), errors.Is(err, tenantperm.ErrRoleNotConfigurable), errors.Is(err, tenant.ErrInvalidName), errors.Is(err, adminuser.ErrPasswordTooShort), errors.Is(err, adminuser.ErrPasswordTooLong):
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
	case errors.Is(err, tenant.ErrQuotaExceeded):
		httpx.ErrorS(c, httpx.SubTenantQuotaExceeded, "已达到可创建租户数上限")
	case errors.Is(err, tenant.ErrInvalidIdentifier):
		httpx.ErrorS(c, httpx.SubTenantIdentifierInvalid, err.Error())
	case errors.Is(err, tenant.ErrInvalidRemark):
		httpx.ErrorS(c, httpx.SubTenantRemarkInvalid, err.Error())
	case errors.Is(err, tenant.ErrIdentifierTaken):
		httpx.ErrorS(c, httpx.SubTenantIdentifierTaken, err.Error())
	default:
		httpx.Fail(c, http.StatusInternalServerError, "操作失败，请稍后再试", err)
	}
}

func bind(c *gin.Context, dst any) bool {
	if c.ContentType() == "application/json" && c.ShouldBindJSON(dst) == nil {
		return true
	}
	httpx.ErrorL(c, http.StatusBadRequest, "请求体须为 JSON")
	return false
}
