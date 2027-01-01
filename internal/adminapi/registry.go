package adminapi

import (
	"context"
	"io"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/bootstrap"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/component"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/dispatch"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpversion"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/reconcile"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tokenaudit"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

// AuthorizerStore 是管理端要的授权方读能力。
type AuthorizerStore interface {
	ListPlatformSummaries(context.Context, *int64, bool) ([]authorizer.PlatformSummary, error)
	GetProfile(ctx context.Context, appID string) (*authorizer.Profile, error)
}

// CallbackStore 是管理端要的回调流水能力。
//
// MarkProcessed 是这里唯一的写：重放的结果必须写回流水，
// 否则界面上看不出这次重放到底做了什么。
type CallbackStore interface {
	List(ctx context.Context, f callback.ListFilter) ([]*callback.Event, error)
	CountByFilter(ctx context.Context, f callback.ListFilter) (int, error)
	GetFiltered(ctx context.Context, id int64, filter callback.ListFilter) (*callback.Event, error)
	MarkProcessed(ctx context.Context, id int64, status int8, processErr string) error
}

// ComponentSecretStore 是管理端要的服务商凭据读能力。
//
// [重要] 管理端只看 UpdatedAt / ExpiresAt 这类元数据，Secret.Value 一律不出接口。
type ComponentSecretStore interface {
	Get(ctx context.Context, componentAppID, kind string) (*component.Secret, error)
}

// Replayer 重放一条回调密文。
//
// source 与 eventID 都取自流水行（handler 那边已经读了整行，是免费的）：
// 前者决定授权方的未注册报文要不要走兜底转发器，后者拼进投递上下文交给下游做去重。
type Replayer interface {
	ReplayEvent(ctx context.Context, e *callback.Event, tenantID *int64) error
}

// EndpointService 是管理端要的事件下推配置能力。
//
// [重要] RotateSecret 与 Save 会返回**明文**密钥，这与「任何端点都不返回 token」
// 那条铁律不冲突：那条针对的是微信凭据（微信签发、本服务只是持有者、另有获取途径），
// 而这个密钥由**本服务生成、签发给下游**，一次性展示是它唯一的分发方式。
// 边界收死在「只在生成的那一次」——Get 恒出掩码。详见 dispatch.Service.RotateSecret。
type EndpointService interface {
	Get(ctx context.Context, appID string) (*dispatch.Endpoint, error)
	GetForTenant(ctx context.Context, tid int64, appID string) (*dispatch.Endpoint, error)
	Save(ctx context.Context, appID, rawURL string, enabled bool) (*dispatch.SaveResult, error)
	SaveAllowPrivate(ctx context.Context, appID, rawURL string, enabled bool) (*dispatch.SaveResult, error)
	SaveForTenant(ctx context.Context, tid int64, appID, rawURL string, enabled bool) (*dispatch.SaveResult, error)
	RotateForTenant(ctx context.Context, tid int64, appID string) (string, error)
	DeleteForTenant(ctx context.Context, tid int64, appID string) error
	RotateSecret(ctx context.Context, appID string) (string, error)
	Delete(ctx context.Context, appID string) error
}

// TokenAuditStore 是管理端要的令牌审计读能力。
//
// [重要] 只读。写入侧走 tokenaudit.Recorder 的异步管道，与这里是两条完全分开的路径——
// 管理端接口若能写审计，那张表就不再是审计了。
type TokenAuditStore interface {
	List(ctx context.Context, f tokenaudit.ListFilter) ([]*tokenaudit.Item, error)
	CountByFilter(ctx context.Context, f tokenaudit.ListFilter) (int, error)
}

type ScreenshotService interface {
	ScreenshotCounts(context.Context, string, int64, []*mpversion.Version) map[int64]int
	AuditScreenshots(context.Context, mpdev.ScreenshotRequest) ([]mpdev.ScreenshotItem, error)
}

// MPDevService 是代小程序开发的全部能力。
//
// 它几乎就是 *mpdev.Service 的全表面。收成接口仍有价值：handler 单测可以注入
// fake，不必真起一个持有微信客户端与数据库的服务。
type MPDevService interface {
	ScreenshotService
	SubscribeService
	ComponentDomains(ctx context.Context, kind string, in mpdev.ComponentDomainChange) (*wxopen.ComponentDomains, error)
	DomainConfirmFile(ctx context.Context) (*wxopen.DomainFile, error)
	PublishComponentDomains(ctx context.Context, in mpdev.PublishInput) (*mpdev.PublishResult, error)
	MPProfileService
	Categories(ctx context.Context, appID string) (*wxopen.CategoryList, error)
	CategoryOptions(ctx context.Context, appID string) ([]wxopen.CategoryOption, error)
	AuditCategories(ctx context.Context, appID string) ([]wxopen.AuditCategory, error)
	ChangeCategory(ctx context.Context, appID, action string, in wxopen.CategoryInput) error
	UploadCategoryFile(ctx context.Context, appID, name string, file io.Reader) (string, error)
	Slots(ctx context.Context, appID string) (*mpdev.Slots, error)
	ListVersions(ctx context.Context, appID string, onlyAudited bool, limit, offset int) ([]*mpversion.Version, int, error)
	Commit(ctx context.Context, appID string, in mpdev.CommitInput) (*mpversion.Version, error)
	QRCode(ctx context.Context, appID, path string) ([]byte, string, error)
	SubmitAudit(ctx context.Context, appID string, in mpdev.AuditInput) (*mpversion.Version, error)
	WithdrawAudit(ctx context.Context, appID string) (*mpversion.Version, error)
	SetAutoRelease(ctx context.Context, appID string, id, auditID int64, enabled bool) (*mpversion.Version, error)
	Release(ctx context.Context, appID string, versionID, auditID int64) (*mpversion.Version, error)
	HistoryVersions(ctx context.Context, appID string) ([]wxopen.HistoryVersion, error)
	Revert(ctx context.Context, appID, appVersion string) error
	SyncFromWeixin(ctx context.Context, appID string) (*mpdev.SyncResult, error)
	Domains(ctx context.Context, appID string) (*mpdev.DomainSettings, error)
	SetDomains(ctx context.Context, appID, action string, d wxopen.Domains) (*wxopen.Domains, error)
	BusinessDomains(ctx context.Context, appID string) (*wxopen.BusinessDomainSettings, error)
	ChangeBusinessDomains(ctx context.Context, appID, action string, domains []string) error
	Privacy(ctx context.Context, appID string, version int) (*wxopen.PrivacySetting, error)
	UploadPrivacyFile(ctx context.Context, appID, filename string, file io.Reader, canWrite func() bool) (string, error)
	SetPrivacy(ctx context.Context, appID string, owner wxopen.PrivacyOwnerSetting,
		items []wxopen.PrivacySettingItem, canWrite func() bool) (*wxopen.PrivacySetting, error)
	Drafts(ctx context.Context) ([]wxopen.TemplateDraft, error)
	Templates(ctx context.Context, templateType int) ([]wxopen.Template, error)
	AddTemplate(ctx context.Context, draftID int64, templateType int) error
	DeleteTemplate(ctx context.Context, templateID int64) error
}

// Registry 是 adminapi 需要的运行时装配能力。
//
// 用接口而非 *bootstrap.Registry，理由与 SetupService / UserStore 一致：
// bootstrap 暴露的是具体仓储类型（内部持有 *sql.DB），单测无从注入 fake。
// 生产侧用 FromRegistry 适配一层，装配处只多一次函数调用。
type Registry interface {
	AuthorizerRepo() AuthorizerStore
	CallbackRepo() CallbackStore
	ComponentRepo() ComponentSecretStore
	TokenAuditRepo() TokenAuditStore
	ComponentAppID() string
	Initialized() bool
	// Ready 触发一次惰性装配并只返回错误，供 auth 分组的就绪门使用。
	//
	// [重要] 门必须用它而不是 Initialized()：后者无副作用、不读库，
	// 多实例下先启动的那台会一直自认未初始化，把整个管理端锁死在 403，
	// 直到别的端点碰巧触发装配。Ready 走 bootstrap 的读库自愈，别的实例
	// 刚完成 setup 时本实例下一个请求就恢复。
	Ready(ctx context.Context) error
	// Replayer 取当前回调管线；未初始化时返回错误。
	// 它走 bootstrap 的读库自愈，所以别的实例刚完成 setup 时本实例无需重启。
	Replayer(ctx context.Context) (Replayer, error)
	// MPDev 取代小程序开发服务；未初始化时返回错误。
	MPDev(ctx context.Context) (MPDevService, error)
	MPFiling(ctx context.Context) (MPFilingService, error)
	// Endpoints 取事件下推配置服务。**不收 ctx、不返回错误**：
	// 下推配置是本地配置，不依赖服务商凭据，没有「未初始化所以拿不到」这回事。
	Endpoints() EndpointService
	// Reconcile 与微信侧对账授权方列表。
	Reconcile(ctx context.Context) (*reconcile.Report, error)
	// ForceRefreshComponentToken / ForceRefreshAuthorizerToken 人工作废令牌并
	// 立即重新取号，返回新令牌的过期时刻。
	//
	// [重要] 签名里只有过期时刻，没有令牌本身 —— 管理端的铁律是任何端点都不返回
	// token。让接口先在类型上就拿不到它，比指望每个 handler 记得别序列化更可靠。
	ForceRefreshComponentToken(ctx context.Context) (time.Time, error)
	ForceRefreshAuthorizerToken(ctx context.Context, appID string) (time.Time, error)
}

// FromRegistry 把 *bootstrap.Registry 适配成 Registry，供 main 装配时使用。
func FromRegistry(r *bootstrap.Registry) Registry { return bootstrapRegistry{r: r} }

// bootstrapRegistry 是 *bootstrap.Registry 的窄化适配器：只把 adminapi 用得到的
// 那几件能力转出去，具体仓储类型收敛成本包定义的接口。
type bootstrapRegistry struct{ r *bootstrap.Registry }

func (b bootstrapRegistry) AuthorizerRepo() AuthorizerStore { return b.r.AuthorizerRepo() }

func (b bootstrapRegistry) CallbackRepo() CallbackStore { return b.r.CallbackRepo() }

func (b bootstrapRegistry) ComponentRepo() ComponentSecretStore { return b.r.ComponentRepo() }

func (b bootstrapRegistry) TokenAuditRepo() TokenAuditStore { return b.r.TokenAuditRepo() }

func (b bootstrapRegistry) ComponentAppID() string { return b.r.ComponentAppID() }

func (b bootstrapRegistry) Initialized() bool { return b.r.Initialized() }

func (b bootstrapRegistry) Ready(ctx context.Context) error { return b.r.Ready(ctx) }

func (b bootstrapRegistry) Replayer(ctx context.Context) (Replayer, error) {
	c, err := b.r.Components(ctx)
	if err != nil {
		return nil, err
	}
	return c.Pipeline, nil
}

func (b bootstrapRegistry) MPDev(ctx context.Context) (MPDevService, error) {
	return b.r.MPDev(ctx)
}

func (b bootstrapRegistry) MPFiling(ctx context.Context) (MPFilingService, error) {
	c, err := b.r.Components(ctx)
	if err != nil {
		return nil, err
	}
	return c.MPFiling, nil
}

func (b bootstrapRegistry) Endpoints() EndpointService { return b.r.DispatchService() }

func (b bootstrapRegistry) Reconcile(ctx context.Context) (*reconcile.Report, error) {
	return b.r.Reconcile(ctx)
}

func (b bootstrapRegistry) ForceRefreshComponentToken(ctx context.Context) (time.Time, error) {
	return b.r.ForceRefreshComponentToken(ctx)
}

func (b bootstrapRegistry) ForceRefreshAuthorizerToken(ctx context.Context, appID string) (time.Time, error) {
	return b.r.ForceRefreshAuthorizerToken(ctx, appID)
}
