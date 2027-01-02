// Package mpdev 承载代小程序开发的业务层：代码模板库、上传体验版、提审、
// 发布、回退、域名与隐私协议，以及代码审核结果回调的处理。
//
// [重要] 四个区域（体验版 / 审核中 / 待发布 / 线上版）是**并行**的，不是线性流程
// （设计 §8）。用 stepper 向导会强加一个现实中不存在的顺序。
package mpdev

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/filestorage"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpversion"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

// 哨兵错误。handler 按它们分流成 4xx，其余一律 500。
var (
	ErrApprovalChanged = errors.New("无法确认待发布的审核单，请先同步审核并核对版本")
	ErrCommitNotSent   = errors.New("体验版提交请求未发出，请稍后重试")
	ErrCommitSave      = errors.New("微信已上传体验版，但本地记账失败，请核对体验版，勿重复提交")
	ErrReleaseSave     = errors.New("微信已发布，本地记录更新失败，请核对线上版本，勿重复发布")
	ErrVersionBusy     = errors.New("当前版本操作正在进行，请稍后再试")
	ErrVersionChanged  = errors.New("版本或审核状态已变化，请刷新后重试")
	// ErrNotMiniProgram 表示该授权方是公众号，够不到代小程序接口。
	// [重要] 必须显式报错而不是静默返回空：静默会让人以为"这个小程序没有版本"。
	ErrNotMiniProgram = errors.New("mpdev: 该授权方不是小程序")
	// ErrNoTrialVersion 表示本地没有任何 commit 记录，无从提审。
	ErrNoTrialVersion = errors.New("mpdev: 尚未上传过代码，没有可提审的体验版")
	// ErrAuditInProgress 表示已有进行中的审核，微信不允许并发提审。
	ErrAuditInProgress = errors.New("mpdev: 已有进行中的审核，请先等待结果或撤回")
	// ErrNoAuditing 表示没有进行中的审核可撤回。
	ErrNoAuditing = errors.New("mpdev: 当前没有进行中的审核")
	// ErrNoApprovedVersion 表示没有审核通过待发布的版本。
	ErrNoApprovedVersion = errors.New("mpdev: 没有审核通过待发布的版本")
	// ErrMissingAppID 表示审核结果回调里拿不到授权方 appid，无法归属。
	ErrMissingAppID = errors.New("mpdev: 审核结果回调缺少授权方 appid")
)

// ComponentTokenProvider 提供 component_access_token（模板库那族用）。
type ComponentTokenProvider interface {
	Token(ctx context.Context) (string, error)
}

// AuthorizerTokenProvider 提供 authorizer_access_token（代小程序那族用）。
type AuthorizerTokenProvider interface {
	Token(ctx context.Context, appID string) (string, error)
}

// WxClient 是本域用到的全部微信接口。收成接口是为了让 service 层能用 fake 单测，
// 不真打微信服务器（*wxopen.Client 天然满足）。
type WxClient interface {
	ModifyComponentDomains(ctx context.Context, token, kind, action string, domains []string, together bool) (*wxopen.ComponentDomains, error)
	DomainConfirmFile(ctx context.Context, token string) (*wxopen.DomainFile, error)
	ProfileClient
	Categories(ctx context.Context, token string) (*wxopen.CategoryList, error)
	CategoryOptions(ctx context.Context, token string) ([]wxopen.CategoryOption, error)
	AuditCategories(ctx context.Context, token string) ([]wxopen.AuditCategory, error)
	ChangeCategory(ctx context.Context, token, action string, in wxopen.CategoryInput) error
	UploadCategoryFile(ctx context.Context, token, name string, file io.Reader) (string, error)
	GetTemplateDraftList(ctx context.Context, componentToken string) ([]wxopen.TemplateDraft, error)
	AddToTemplate(ctx context.Context, componentToken string, draftID int64, templateType int) error
	GetTemplateList(ctx context.Context, componentToken string, templateType int) ([]wxopen.Template, error)
	DeleteTemplate(ctx context.Context, componentToken string, templateID int64) error

	Commit(ctx context.Context, token string, in wxopen.CommitInput) error
	GetQRCode(ctx context.Context, token, path string) ([]byte, string, error)
	SubmitAudit(ctx context.Context, token string, in wxopen.SubmitAuditInput) (int64, error)
	UndoCodeAudit(ctx context.Context, token string) error
	GetLatestAuditStatus(ctx context.Context, token string) (*wxopen.AuditStatus, error)
	Release(ctx context.Context, token string) error
	GetHistoryVersions(ctx context.Context, token string) ([]wxopen.HistoryVersion, error)
	RevertCodeRelease(ctx context.Context, token, appVersion string) error
	ModifyDomain(ctx context.Context, token, action string, d wxopen.Domains) (*wxopen.Domains, error)
	GetEffectiveDomain(ctx context.Context, token string) (*wxopen.Domains, error)
	BusinessDomains(ctx context.Context, token string) (*wxopen.BusinessDomainSettings, error)
	ChangeBusinessDomains(ctx context.Context, token, action string, domains []string) error
	GetPrivacySettingForVersion(ctx context.Context, token string, version int) (*wxopen.PrivacySetting, error)
	UploadPrivacyFile(ctx context.Context, token, filename string, file io.Reader) (string, error)
	SetPrivacySetting(ctx context.Context, token string, owner wxopen.PrivacyOwnerSetting,
		items []wxopen.PrivacySettingItem, sdkPrivacy json.RawMessage) error
}

// ScreenshotRepository 复用持久任务，并在下载、上传前重新校验任务快照。
type ScreenshotRepository interface {
	mpversion.ScreenshotStore
	ScreenshotStates(context.Context, mpversion.ScreenshotKey) ([]mpversion.ScreenshotState, error)
	RetryScreenshot(context.Context, mpversion.ScreenshotJob) error
	CheckScreenshot(context.Context, mpversion.ScreenshotJob) error
}

// ScreenshotFiles 的目录约束同时用于私有保存和授权读取。
type ScreenshotFiles interface {
	Save(context.Context, string, string, []byte) (filestorage.File, error)
	BrowserURLs(context.Context, int64, string) (string, string, error)
}

// VersionStore 是本域要的版本流水能力。
type VersionStore interface {
	MarkReleased(ctx context.Context, v *mpversion.Version, note string) error
	ByAuditID(ctx context.Context, appID string, auditID int64) (*mpversion.Version, error)
	FinishAudit(ctx context.Context, v *mpversion.Version) (bool, error)
	FillAuditScreenshot(ctx context.Context, previous *mpversion.Version, raw string, evidence mpversion.AuditEvidence) (bool, error)

	Insert(ctx context.Context, v *mpversion.Version) error
	Latest(ctx context.Context, appID string) (*mpversion.Version, error)
	LatestByStage(ctx context.Context, appID, stage string) (*mpversion.Version, error)
	List(ctx context.Context, appID string, onlyAudited bool, limit, offset int) ([]*mpversion.Version, error)
	Count(ctx context.Context, appID string, onlyAudited bool) (int, error)
	Update(ctx context.Context, v *mpversion.Version) error
}

// ProfileStore 读账号信息：判断账号类型，以及给自定义事件取原始 ID。
type ProfileStore interface {
	GetProfile(ctx context.Context, appID string) (*authorizer.Profile, error)
}

// EventSink 把本服务生成的授权方事件落流水并下推给下游（*callback.Pipeline 天然满足）。
type EventSink interface {
	Emit(ctx context.Context, authorizerAppID string, plainXML []byte) error
}

// CommitInput 是上传体验版的入参。
type CommitInput struct {
	TemplateID  int64
	UserVersion string
	UserDesc    string
	ExtJSON     string
}

// AuditInput 是提交审核的入参。ItemList 留空是正常用法。
type AuditInput struct {
	AutoRelease         bool
	VersionID           int64
	VersionDesc         string
	UseTrialDescription bool
	FeedbackInfo        string
	// ItemList 是透传给微信的类目覆盖，用 any 承接已解析的 JSON。
	ItemList any
}

// Slots 是四个并行区域。任一为 nil 表示该槽位当前为空。
type Slots struct {
	// Trial 是体验版：本地最后一次 commit 的那一行。
	Trial *mpversion.Version
	// Auditing 是进行中的审核。
	Auditing *mpversion.Version
	// Released 是线上版。
	Released *mpversion.Version
	// Approved 是审核通过、等待发布的版本。
	Approved *mpversion.Version
}

// SyncResult 是「与微信校准」的结果。
//
// [重要] 只有审核槽位能被权威校准。微信没有提供「当前线上版本是什么」的查询接口，
// get_history_version 返回的是**可回退的历史版本**，不是当前线上版 ——
// 所以线上版这一格只能原样把历史列表交给使用者判断，不做自动回填。
type SyncResult struct {
	// AuditApplied 表示这次校准是否真的改动了本地审核状态。
	AuditApplied bool
	// Audit 是微信侧最近一次审核单的状态；无审核记录时为 nil。
	Audit *wxopen.AuditStatus
	// HistoryVersions 是微信侧可回退的历史版本列表。
	HistoryVersions []wxopen.HistoryVersion
}

// DomainSettings 同时给出「已配置」与「已生效」两份域名。
//
// 两者不一致是**正常状态**而不是故障：改了域名但还没发布新版时就会不同。
// 只显示一份会让人以为改动没生效。
type DomainSettings struct {
	Configured *wxopen.Domains
	Effective  *wxopen.Domains
}
