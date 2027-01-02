package mpdev

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpversion"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

// Deps 是 Service 的依赖。
type Deps struct {
	Subscribe          SubscribeClient
	InvalidateToken    func(context.Context, string) error
	Cache              cache.Cache
	Wx                 WxClient
	ComponentToken     ComponentTokenProvider
	AuthToken          AuthorizerTokenProvider
	Versions           VersionStore
	Screenshots        ScreenshotRepository
	ScreenshotMaterial func(context.Context, string, string) (wxopen.OfficialMaterial, error)
	ScreenshotFiles    func(context.Context) (ScreenshotFiles, error)
	ScreenshotBinding  func(context.Context, string) (mpversion.ScreenshotBinding, error)
	Profiles           ProfileStore
	ProfileData        ProfileData
	// Events 接收提审、撤回成功后的自定义事件。为 nil 时不发。
	Events EventSink
	Logger *slog.Logger
}

// Service 是代小程序开发的业务层。
type Service struct{ d Deps }

// NewService 构造服务。
func NewService(d Deps) *Service {
	if d.Cache == nil {
		d.Cache = cache.NewLocal()
	}
	return &Service{d: d}
}

// miniProgramToken 一次做完两件必做的事：确认账号类型、取授权方令牌。
//
// [重要] 类型检查不能省。公众号也有 authorizer_access_token，拿它去调 /wxa/*
// 会得到一个语焉不详的 errcode，排查时完全看不出根因是"这个号根本不是小程序"。
func (s *Service) miniProgramToken(ctx context.Context, appID string) (string, error) {
	p, err := s.d.Profiles.GetProfile(ctx, appID)
	switch {
	case errors.Is(err, authorizer.ErrNotFound):
		// 账号信息行可能只是还没拉过（授权落库时账号信息那一步可能失败过），不能据此断言不是小程序。
		// 放行，让微信侧去拒绝——那比在这里猜错要好。
		s.d.Logger.Warn("mpdev: 授权方账号信息缺失，跳过小程序类型校验", "appid", appID)
	case err != nil:
		return "", fmt.Errorf("mpdev.miniProgramToken 读账号信息: %w", err)
	case p.AccountType != accountTypeMiniProgram:
		return "", ErrNotMiniProgram
	}

	token, err := s.d.AuthToken.Token(ctx, appID)
	if err != nil {
		return "", fmt.Errorf("mpdev.miniProgramToken 取授权方令牌: %w", err)
	}
	return token, nil
}

// accountTypeMiniProgram 与 authorizer.Profile.AccountType 的取值对齐：1 公众号 / 2 小程序。
const accountTypeMiniProgram = 2

// latestOrNil 把 ErrNotFound 折叠成 nil —— 槽位为空不是错误。
func latestOrNil(v *mpversion.Version, err error) (*mpversion.Version, error) {
	if errors.Is(err, mpversion.ErrNotFound) {
		return nil, nil
	}
	return v, err
}

// Slots 取体验版、审核中、待发布和线上版。
func (s *Service) Slots(ctx context.Context, appID string) (*Slots, error) {
	trial, err := latestOrNil(s.d.Versions.Latest(ctx, appID))
	if err != nil {
		return nil, fmt.Errorf("mpdev.Slots 取体验版: %w", err)
	}
	auditing, err := latestOrNil(s.d.Versions.LatestByStage(ctx, appID, mpversion.StageAuditing))
	if err != nil {
		return nil, fmt.Errorf("mpdev.Slots 取审核中: %w", err)
	}
	released, err := latestOrNil(s.d.Versions.LatestByStage(ctx, appID, mpversion.StageReleased))
	if err != nil {
		return nil, fmt.Errorf("mpdev.Slots 取线上版: %w", err)
	}
	approved, err := latestOrNil(s.d.Versions.LatestByStage(ctx, appID, mpversion.StageAuditOK))
	if err != nil {
		return nil, fmt.Errorf("mpdev.Slots 取待发布: %w", err)
	}
	return &Slots{Trial: trial, Auditing: auditing, Released: released, Approved: approved}, nil
}

// ListVersions 分页列出版本流水。onlyAudited 为 true 时只列提审过的（审核记录页）。
func (s *Service) ListVersions(
	ctx context.Context, appID string, onlyAudited bool, limit, offset int,
) ([]*mpversion.Version, int, error) {
	items, err := s.d.Versions.List(ctx, appID, onlyAudited, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	total, err := s.d.Versions.Count(ctx, appID, onlyAudited)
	if err != nil {
		return nil, 0, err
	}
	return items, total, nil
}

// Commit 用模板库里的模板为该小程序上传代码并生成体验版。
//
// [重要] 微信调用成功之后才落库。反过来（先落库再调微信）会在微信失败时
// 留下一条根本不存在的"体验版"，而界面把本地那一行当真相源展示。
func (s *Service) Commit(ctx context.Context, appID string, in CommitInput) (*mpversion.Version, error) {
	ctx, unlock, err := s.lockVersion(ctx, appID)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCommitNotSent, err)
	}
	defer unlock()

	token, err := s.miniProgramToken(ctx, appID)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCommitNotSent, err)
	}

	if err := s.d.Wx.Commit(ctx, token, wxopen.CommitInput{
		TemplateID:  in.TemplateID,
		ExtJSON:     in.ExtJSON,
		UserVersion: in.UserVersion,
		UserDesc:    in.UserDesc,
	}); err != nil {
		return nil, fmt.Errorf("mpdev.Commit 调微信: %w", err)
	}

	now := time.Now()
	v := &mpversion.Version{
		AuthorizerAppID: appID,
		TemplateID:      in.TemplateID,
		UserVersion:     in.UserVersion,
		UserDesc:        in.UserDesc,
		ExtJSON:         in.ExtJSON,
		Stage:           mpversion.StageCommitted,
		CommittedAt:     &now,
	}
	if err := s.d.Versions.Insert(ctx, v); err != nil {
		// 微信侧已经成功了，本地记账失败只能告警——不能反过来说"上传失败"。
		s.d.Logger.Error("mpdev: 体验版已上传但本地记账失败", "appid", appID, "err", err)
		return nil, fmt.Errorf("%w: %w", ErrCommitSave, err)
	}
	s.d.Logger.Info("mpdev: 体验版已上传",
		"appid", appID, "template_id", in.TemplateID, "user_version", in.UserVersion)
	return v, nil
}

// QRCode 取体验版二维码的图片二进制。
func (s *Service) QRCode(ctx context.Context, appID, path string) ([]byte, string, error) {
	token, err := s.miniProgramToken(ctx, appID)
	if err != nil {
		return nil, "", err
	}
	return s.d.Wx.GetQRCode(ctx, token, path)
}

// 截图归属核验失败时不给出归属，不影响原有提审和回调处理。
func (s *Service) screenshotBinding(ctx context.Context, appID string) mpversion.ScreenshotBinding {
	if s.d.ScreenshotBinding == nil {
		return mpversion.ScreenshotBinding{}
	}
	ctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	b, err := s.d.ScreenshotBinding(ctx, appID)
	if err != nil {
		s.d.Logger.Warn("mpdev: 未能核验审核截图归属", "appid", appID)
		return mpversion.ScreenshotBinding{}
	}
	return b
}

// SubmitAudit 把当前体验版提交审核。
func (s *Service) SubmitAudit(ctx context.Context, appID string, in AuditInput) (*mpversion.Version, error) {
	ctx, unlock, err := s.lockVersion(ctx, appID)
	if err != nil {
		return nil, err
	}
	defer unlock()

	token, err := s.miniProgramToken(ctx, appID)
	if err != nil {
		return nil, err
	}

	// 先挡本地已知的并发提审：微信也会拒，但本地拒绝的报错能说清是哪一单。
	if auditing, err := latestOrNil(s.d.Versions.LatestByStage(ctx, appID, mpversion.StageAuditing)); err != nil {
		return nil, fmt.Errorf("mpdev.SubmitAudit 查进行中审核: %w", err)
	} else if auditing != nil {
		return nil, ErrAuditInProgress
	}

	trial, err := latestOrNil(s.d.Versions.Latest(ctx, appID))
	if err != nil {
		return nil, fmt.Errorf("mpdev.SubmitAudit 取体验版: %w", err)
	}
	if trial == nil {
		return nil, ErrNoTrialVersion
	}

	if (in.AutoRelease || in.VersionID != 0) && trial.ID != in.VersionID {
		return nil, ErrVersionChanged
	}
	if in.UseTrialDescription {
		in.VersionDesc = trial.UserDesc
	}
	before := s.screenshotBinding(ctx, appID)
	submittedAt := time.Now().Unix()
	auditID, err := s.d.Wx.SubmitAudit(ctx, token, wxopen.SubmitAuditInput{
		VersionDesc:  in.VersionDesc,
		FeedbackInfo: in.FeedbackInfo,
		ItemList:     in.ItemList,
	})
	if err != nil {
		return nil, fmt.Errorf("mpdev.SubmitAudit 调微信: %w", err)
	}
	// 微信侧已经提审成功，先通知下游，本地记账失败也不影响这件事已经发生。
	s.emitAuditAction(ctx, appID, callback.EventWxcAuditSubmit, auditID, time.Now())

	trial.Stage = mpversion.StageAuditing
	trial.AuditID = auditID
	// 滚动升级时可能由旧实例结束审核，须由新版处理器显式核验截图来源后才开放。
	trial.AuditEvidence = mpversion.AuditEvidence{AuditEvidenceID: auditID, AuditSubmittedAt: submittedAt, AuditScreenshotUnverified: true}
	if before.Equal(s.screenshotBinding(ctx, appID)) && trial.AuthorizerAppID == appID {
		trial.AuditTenantID, trial.AuditBoundAt = before.TenantID, &before.BoundAt
	}
	trial.AutoRelease = in.AutoRelease
	trial.AutoReleaseStatus = mpversion.AutoNone
	trial.AutoReleaseError = ""
	trial.AuditedAt = nil
	trial.AuditReason = ""
	trial.AuditScreenshot = ""
	if err := s.d.Versions.Update(ctx, trial); err != nil {
		s.d.Logger.Error("mpdev: 已提审但本地记账失败", "appid", appID, "audit_id", auditID, "err", err)
		return nil, fmt.Errorf("mpdev.SubmitAudit 落库（已提审 audit_id=%d，但本地未记账）: %w", auditID, err)
	}
	s.d.Logger.Info("mpdev: 已提交审核", "appid", appID, "audit_id", auditID)
	return trial, nil
}

// WithdrawAudit 撤回进行中的审核。微信限制每天最多 3 次。
//
// 撤回后该行退回 committed（体验版仍在），audit_id 保留 ——
// 「stage=committed 且 audit_id≠0」就是"撤回过"的本地表示，见 mpversion 的模型注释。
func (s *Service) WithdrawAudit(ctx context.Context, appID string) (*mpversion.Version, error) {
	ctx, unlock, err := s.lockVersion(ctx, appID)
	if err != nil {
		return nil, err
	}
	defer unlock()

	token, err := s.miniProgramToken(ctx, appID)
	if err != nil {
		return nil, err
	}

	auditing, err := latestOrNil(s.d.Versions.LatestByStage(ctx, appID, mpversion.StageAuditing))
	if err != nil {
		return nil, fmt.Errorf("mpdev.WithdrawAudit 查进行中审核: %w", err)
	}
	if auditing == nil {
		return nil, ErrNoAuditing
	}

	if err := s.d.Wx.UndoCodeAudit(ctx, token); err != nil {
		return nil, fmt.Errorf("mpdev.WithdrawAudit 调微信: %w", err)
	}
	s.emitAuditAction(ctx, appID, callback.EventWxcAuditWithdraw, auditing.AuditID, time.Now())

	auditing.Stage = mpversion.StageCommitted
	auditing.Note = appendNote(auditing.Note, "审核已由管理员撤回")
	if err := s.d.Versions.Update(ctx, auditing); err != nil {
		return nil, fmt.Errorf("mpdev.WithdrawAudit 落库（微信侧已撤回）: %w", err)
	}
	s.d.Logger.Info("mpdev: 已撤回审核", "appid", appID, "audit_id", auditing.AuditID)
	return auditing, nil
}

// Release 发布审核通过的版本。
func (s *Service) Release(ctx context.Context, appID string, versionID, auditID int64) (*mpversion.Version, error) {
	ctx, unlock, err := s.lockVersion(ctx, appID)
	if err != nil {
		return nil, err
	}
	defer unlock()

	token, err := s.miniProgramToken(ctx, appID)
	if err != nil {
		return nil, err
	}

	approved, err := latestOrNil(s.d.Versions.LatestByStage(ctx, appID, mpversion.StageAuditOK))
	if err != nil {
		return nil, fmt.Errorf("mpdev.Release 查待发布版本: %w", err)
	}
	if approved == nil {
		return nil, ErrNoApprovedVersion
	}

	if approved.ID != versionID || approved.AuditID != auditID || approved.AutoReleaseStatus == mpversion.AutoRunning {
		return nil, ErrVersionChanged
	}
	latest, err := s.d.Wx.GetLatestAuditStatus(ctx, token)
	// 微信发布接口不接受目标版本号，只有最新审核单能明确证明发布目标。
	if err != nil || latest == nil || auditID <= 0 || latest.AuditID != auditID || latest.Status != wxopen.AuditStatusSuccess {
		return nil, ErrApprovalChanged
	}
	if err := s.publish(ctx, approved, token, false); err != nil {
		return nil, err
	}
	return approved, nil
}

// HistoryVersions 列出微信侧可回退的历史版本。
func (s *Service) HistoryVersions(ctx context.Context, appID string) ([]wxopen.HistoryVersion, error) {
	token, err := s.miniProgramToken(ctx, appID)
	if err != nil {
		return nil, err
	}
	return s.d.Wx.GetHistoryVersions(ctx, token)
}

// Revert 回退线上版本。appVersion 为空表示回退到上一个版本。
func (s *Service) Revert(ctx context.Context, appID, appVersion string) error {
	ctx, unlock, err := s.lockVersion(ctx, appID)
	if err != nil {
		return err
	}
	defer unlock()

	token, err := s.miniProgramToken(ctx, appID)
	if err != nil {
		return err
	}
	if err := s.d.Wx.RevertCodeRelease(ctx, token, appVersion); err != nil {
		return fmt.Errorf("mpdev.Revert 调微信: %w", err)
	}

	target := appVersion
	if target == "" {
		target = "上一个版本"
	}
	s.supersede(ctx, appID, "已回退到 "+target)

	// 找本地那一行目标版本，把它标回线上版。找不到就补一条占位行：
	// 回退目标可能是本系统上线之前发布的，本地没有它的 commit 记录，
	// 而"线上版"这一格空着比标错更难查。
	s.markReverted(ctx, appID, appVersion)
	s.d.Logger.Info("mpdev: 已回退线上版本", "appid", appID, "app_version", appVersion)
	return nil
}

// SyncFromWeixin 与微信校准审核状态。用于回调丢失时的手工补救（设计 §8）。
func (s *Service) SyncFromWeixin(ctx context.Context, appID string) (*SyncResult, error) {
	ctx, unlock, err := s.lockVersion(ctx, appID)
	if err != nil {
		return nil, err
	}
	defer unlock()

	token, err := s.miniProgramToken(ctx, appID)
	if err != nil {
		return nil, err
	}

	if err := s.recoverRunning(ctx, appID); err != nil {
		return nil, err
	}
	out := &SyncResult{}

	// 从没提交过审核时微信回 errcode（而不是空结果），那不是故障，不该让整个校准失败。
	audit, err := s.d.Wx.GetLatestAuditStatus(ctx, token)
	switch {
	case err == nil:
		out.Audit = audit
		applied, applyErr := s.applyAuditStatus(ctx, appID, token, audit)
		if applyErr != nil {
			return nil, applyErr
		}
		out.AuditApplied = applied
	case isAPIError(err):
		s.d.Logger.Info("mpdev: 微信侧无审核记录或查询被拒", "appid", appID, "err", err)
	default:
		return nil, fmt.Errorf("mpdev.SyncFromWeixin 查最近审核: %w", err)
	}

	history, err := s.d.Wx.GetHistoryVersions(ctx, token)
	switch {
	case err == nil:
		out.HistoryVersions = history
	case isAPIError(err):
		s.d.Logger.Info("mpdev: 微信侧无历史版本", "appid", appID, "err", err)
	default:
		return nil, fmt.Errorf("mpdev.SyncFromWeixin 查历史版本: %w", err)
	}

	return out, nil
}

// applyAuditStatus 把微信侧的审核状态回填到本地那一行。
func (s *Service) applyAuditStatus(ctx context.Context, appID, token string, a *wxopen.AuditStatus) (bool, error) {
	stage, done := stageFromAuditStatus(a.Status)
	if !done {
		return false, nil // 仍在审核中或已撤回，本地无需改动
	}

	if a.AuditID == 0 {
		return false, nil
	}
	row, err := s.rowForAudit(ctx, appID, a)
	if err != nil || row == nil {
		return false, err
	}
	row.Note = appendNote(row.Note, "由「与微信校准」回填")
	row.AuditScreenshotUnverified = stage != mpversion.StageAuditFail || a.ScreenShot == ""
	applied, err := s.recordAudit(ctx, row, stage, a.Reason, a.ScreenShot, time.Now())
	if err == nil && applied && row.AutoReleaseStatus == mpversion.AutoRunning {
		err = s.autoRelease(ctx, row, token, "sync")
	}
	return applied, err
}

// stageFromAuditStatus 把微信的审核状态码映射成本地阶段。
// 第二个返回值为 false 表示"还没有终态，本地不该改"。
//
// [重要] 微信这套码里 0 是成功不是"未开始"（见 wxopen.AuditStatus* 常量）。
func stageFromAuditStatus(status int) (string, bool) {
	switch status {
	case wxopen.AuditStatusSuccess:
		return mpversion.StageAuditOK, true
	case wxopen.AuditStatusRejected:
		return mpversion.StageAuditFail, true
	default:
		// 审核中 / 已撤回 / 审核延后：都不是终态。
		return "", false
	}
}

// rowForAudit 找该审核单对应的本地行；找不到就补一条占位行。
//
// 补占位行是刻意的：审核可能是在微信开发者工具里提交的，本地没有 commit 记录。
// 把这个事实丢掉，"审核记录"页就会与微信侧不一致且无从解释。
func (s *Service) rowForAudit(
	ctx context.Context, appID string, audit *wxopen.AuditStatus,
) (*mpversion.Version, error) {
	auditID := audit.AuditID
	auditing, err := latestOrNil(s.d.Versions.LatestByStage(ctx, appID, mpversion.StageAuditing))
	if err != nil {
		return nil, fmt.Errorf("mpdev.rowForAudit 查进行中审核: %w", err)
	}
	if auditing != nil {
		if auditID != 0 && auditing.AuditID != auditID {
			return nil, nil
		}
		return auditing, nil
	}
	if auditID != 0 {
		known, err := latestOrNil(s.d.Versions.ByAuditID(ctx, appID, auditID))
		if err != nil {
			return nil, err
		}
		if known != nil {
			// 只传入查单原文，不能用不带单号的回调字段补历史图。
			if known.AuthorizerAppID == appID && known.AuditID == auditID && known.Stage == mpversion.StageAuditFail && audit.Status == wxopen.AuditStatusRejected {
				s.fillAuditScreenshot(ctx, known, audit.ScreenShot, audit.SubmitAuditTime)
			}
			return nil, nil
		}
	}

	v := &mpversion.Version{
		AuthorizerAppID: appID,
		UserVersion:     audit.UserVersion,
		Stage:           mpversion.StageAuditing,
		AuditID:         auditID,
		Note:            "本地无对应 commit 记录（可能在微信开发者工具中提交）",
	}
	// 外部单只能使用本次同一账号查单返回的提审时间；占位行创建时间不代表提审时间。
	v.AuditScreenshotUnverified = true
	if auditID > 0 && audit.SubmitAuditTime > 0 && audit.SubmitAuditTime <= time.Now().Unix() {
		v.AuditEvidenceID, v.AuditSubmittedAt = auditID, audit.SubmitAuditTime
		if b := s.screenshotBinding(ctx, appID); b.TenantID > 0 && !b.BoundAt.IsZero() && audit.SubmitAuditTime > b.BoundAt.Unix() {
			v.AuditTenantID, v.AuditBoundAt = b.TenantID, &b.BoundAt
		}
	}
	if err := s.d.Versions.Insert(ctx, v); err != nil {
		return nil, fmt.Errorf("mpdev.rowForAudit 补占位行: %w", err)
	}
	return v, nil
}

// supersede 把当前线上版标为已被顶替。失败只记日志：
// 微信侧的发布/回退已经生效了，本地记账失败不该把成功报成失败。
func (s *Service) supersede(ctx context.Context, appID, note string) {
	cur, err := latestOrNil(s.d.Versions.LatestByStage(ctx, appID, mpversion.StageReleased))
	if err != nil {
		s.d.Logger.Error("mpdev: 查当前线上版失败", "appid", appID, "err", err)
		return
	}
	if cur == nil {
		return
	}
	cur.Stage = mpversion.StageSuperseded
	cur.Note = appendNote(cur.Note, note)
	if err := s.d.Versions.Update(ctx, cur); err != nil {
		s.d.Logger.Error("mpdev: 标记旧线上版失败", "appid", appID, "id", cur.ID, "err", err)
	}
}

// markReverted 把回退目标标为线上版。
func (s *Service) markReverted(ctx context.Context, appID, appVersion string) {
	now := time.Now()
	note := "由回退操作置为线上版"

	if appVersion != "" {
		rows, err := s.d.Versions.List(ctx, appID, false, versionLookupLimit, 0)
		if err != nil {
			s.d.Logger.Error("mpdev: 查回退目标失败", "appid", appID, "err", err)
			return
		}
		for _, r := range rows {
			if r.UserVersion != appVersion || r.Stage == mpversion.StageReleased {
				continue
			}
			r.Stage = mpversion.StageReleased
			r.ReleasedAt = &now
			r.Note = appendNote(r.Note, note)
			if err := s.d.Versions.Update(ctx, r); err != nil {
				s.d.Logger.Error("mpdev: 标记回退目标失败", "appid", appID, "id", r.ID, "err", err)
			}
			return
		}
	}

	v := &mpversion.Version{
		AuthorizerAppID: appID,
		UserVersion:     appVersion,
		Stage:           mpversion.StageReleased,
		ReleasedAt:      &now,
		Note:            "回退目标，本地无对应 commit 记录",
	}
	if err := s.d.Versions.Insert(ctx, v); err != nil {
		s.d.Logger.Error("mpdev: 补回退目标占位行失败", "appid", appID, "err", err)
	}
}

// versionLookupLimit 是按版本号回查时扫描的行数上限。
// 回退目标必然是较近的版本，翻全表没有意义。
const versionLookupLimit = 200

// appendNote 追加一条备注，用 ; 分隔。列宽 512，超出就丢掉最早的部分——
// note 是给人看的辅助信息，截断比让整条 UPDATE 失败要好。
func appendNote(old, add string) string {
	const maxNote = 500
	s := add
	if old != "" {
		s = old + "; " + add
	}
	if len(s) > maxNote {
		s = s[len(s)-maxNote:]
	}
	return s
}

// displayVersion 给日志与备注用的版本标识。
func displayVersion(v *mpversion.Version) string {
	if v.UserVersion != "" {
		return v.UserVersion
	}
	return fmt.Sprintf("#%d", v.ID)
}

// isAPIError 判断错误是不是微信业务错误（errcode 非 0）。
// 这类错误代表"微信明确回答了，只是答案是否定的"，与网络/解析失败要分开处理。
func isAPIError(err error) bool {
	var apiErr *wxopen.APIError
	return errors.As(err, &apiErr)
}
