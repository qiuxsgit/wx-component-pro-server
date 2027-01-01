package mpdev

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"log/slog"
	"slices"
	"sync"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/filestorage"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpversion"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

// ScreenshotDir 保存和签发地址使用同一目录，不把微信素材 ID 用作路径。
func ScreenshotDir(key mpversion.ScreenshotKey) string {
	return fmt.Sprintf("wxcp-mp-audit/%d/%d", key.VersionID, key.AuditID)
}

// RunScreenshotWorkers 每轮重新取得当前组件，尚未完成初始化时等待。仅轮询本地任务，不查微信审核状态。
func RunScreenshotWorkers(ctx context.Context, current func(context.Context) (*Service, error), logger *slog.Logger) {
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			for ctx.Err() == nil {
				svc, err := current(ctx)
				if err == nil && svc != nil {
					var worked bool
					worked, err = svc.ProcessScreenshot(ctx)
					if err == nil && worked {
						continue
					}
				}
				if err != nil && ctx.Err() == nil {
					logger.Warn("mpdev: 审核截图任务调度失败")
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(2 * time.Second):
				}
			}
		})
	}
	wg.Wait()
}

// ProcessScreenshot 最多处理一张。网络、存储错误只写入重试状态，不向调用者传播上游原文。
func (s *Service) ProcessScreenshot(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	job, err := s.d.Screenshots.Claim(ctx, time.Now())
	if err != nil || job == nil {
		return false, err
	}
	// 给最终事务留一秒；进程中断或最终事务失败时由下一领取者接管过期租约。
	deadline, _ := ctx.Deadline()
	work, stop := context.WithDeadline(ctx, deadline.Add(-time.Second))
	defer stop()
	id, err := s.saveScreenshot(work, *job)
	if errors.Is(err, mpversion.ErrScreenshotStale) {
		return true, nil
	}
	result := mpversion.ScreenshotResult{FileID: id}
	if err != nil && screenshotRetryable(err) {
		switch job.Attempts {
		case 1:
			result.RetryAt = time.Now().Add(10 * time.Second)
		case 2:
			result.RetryAt = time.Now().Add(60 * time.Second)
		}
	}
	if ctx.Err() != nil {
		return true, ctx.Err()
	}
	err = s.d.Screenshots.Finish(ctx, *job, result)
	if errors.Is(err, mpversion.ErrScreenshotStale) {
		return true, nil
	}
	return true, err
}

func screenshotRetryable(err error) bool {
	var api *wxopen.APIError
	if errors.As(err, &api) {
		return api.ErrCode == -1 || api.ErrCode == 45009 || api.ErrCode == 45011 || wxopen.IsTokenInvalid(err)
	}
	return !errors.Is(err, wxopen.ErrInvalidMaterial) && !errors.Is(err, ErrNotMiniProgram) && !errors.Is(err, authorizer.ErrNeedReauth) &&
		!errors.Is(err, filestorage.ErrNotConfigured) && !errors.Is(err, filestorage.ErrOrigin) && !errors.Is(err, filestorage.ErrInvalid)
}

func (s *Service) saveScreenshot(ctx context.Context, job mpversion.ScreenshotJob) (int64, error) {
	if job.LeaseToken == "" || !job.LeaseUntil.After(time.Now()) {
		return 0, mpversion.ErrScreenshotStale
	}
	token, err := s.miniProgramToken(ctx, job.AppID)
	if err != nil {
		return 0, err
	}
	if err = s.d.Screenshots.CheckScreenshot(ctx, job); err != nil {
		return 0, err
	}
	material, err := s.d.ScreenshotMaterial(ctx, token, job.MediaID)
	if err != nil {
		if wxopen.IsTokenInvalid(err) && s.d.InvalidateToken != nil {
			if invalidateErr := s.d.InvalidateToken(ctx, job.AppID); invalidateErr != nil {
				s.d.Logger.Warn("mpdev: 审核截图令牌失效处理失败", "version_id", job.VersionID)
			}
		}
		return 0, err
	}
	ext := screenshotExtension(material.Bytes)
	if ext == "" {
		return 0, wxopen.ErrInvalidMaterial
	}
	files, err := s.d.ScreenshotFiles(ctx)
	if err != nil {
		return 0, err
	}
	if err = s.d.Screenshots.CheckScreenshot(ctx, job); err != nil {
		return 0, err
	}
	file, err := files.Save(ctx, ScreenshotDir(job.ScreenshotKey), fmt.Sprintf("screenshot-%d.%s", job.Position, ext), material.Bytes)
	if err != nil {
		return 0, err
	}
	return file.ID, nil
}

func screenshotExtension(data []byte) string {
	if len(data) == 0 || len(data) > 10<<20 {
		return ""
	}
	cfg, kind, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || kind != "jpeg" && kind != "png" || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 25_000_000/cfg.Height {
		return ""
	}
	// 只有文件头有效不足以确认整张图片可用，拒绝被截断或损坏的素材。
	if _, _, err = image.Decode(bytes.NewReader(data)); err != nil {
		return ""
	}
	if kind == "jpeg" {
		return "jpg"
	}
	return kind
}

func screenshotKey(v *mpversion.Version) mpversion.ScreenshotKey {
	return mpversion.ScreenshotKey{AppID: v.AuthorizerAppID, VersionID: v.ID, AuditID: v.AuditID}
}

// EnsureScreenshots 由仓储校验当前归属和素材，仅补建缺项，已失败的任务不会重置。
func (s *Service) EnsureScreenshots(ctx context.Context, key mpversion.ScreenshotKey) error {
	if s.d.Screenshots == nil {
		return mpversion.ErrScreenshotStale
	}
	return s.d.Screenshots.Ensure(ctx, key)
}

// ScreenshotCounts 只查询一次当前归属，历史图在首次展开前也有数量。核验失败不影响原版本列表。
func (s *Service) ScreenshotCounts(ctx context.Context, appID string, tenantID int64, versions []*mpversion.Version) map[int64]int {
	var counts map[int64]int
	var binding mpversion.ScreenshotBinding
	for _, v := range versions {
		if v == nil || v.AuthorizerAppID != appID || v.AuditScreenshot == "" || v.AuditScreenshotUnverified {
			continue
		}
		if counts == nil {
			binding = s.screenshotBinding(ctx, appID)
			if binding.TenantID <= 0 || tenantID != 0 && binding.TenantID != tenantID {
				return nil
			}
			counts = make(map[int64]int)
		}
		if v.ScreenshotOwnedBy(binding) {
			counts[v.ID] = len(mpversion.ScreenshotIDs(v.AuditScreenshot))
		}
	}
	return counts
}

type ScreenshotItem struct {
	Position   int    `json:"position"`
	Status     string `json:"status"`
	PreviewURL string `json:"preview_url,omitempty"`
	FetchURL   string `json:"fetch_url,omitempty"`
}

type ScreenshotRequest struct {
	Key           mpversion.ScreenshotKey
	TenantID      int64 // 平台管理员为 0，仍须核验提审时与当前的账号归属。
	Ensure        bool
	RetryPosition int
	Visible       func() bool
}

var ErrScreenshotPosition = errors.New("mpdev: 请选择获取失败的截图")
var errScreenshotSigning = errors.New("mpdev: 截图地址签发失败")

// AuditScreenshots 只读本地状态；两种显式写操作只登记任务，不向微信发请求。
func (s *Service) AuditScreenshots(ctx context.Context, req ScreenshotRequest) ([]ScreenshotItem, error) {
	if s.d.Screenshots == nil || req.Visible == nil {
		return nil, mpversion.ErrScreenshotStale
	}
	states, err := s.d.Screenshots.ScreenshotStates(ctx, req.Key)
	if err != nil {
		return nil, err
	}
	if req.TenantID != 0 && len(states) > 0 && states[0].TenantID != req.TenantID {
		return nil, mpversion.ErrScreenshotStale
	}
	// 缺行在本次读取中已占有 pending 位置。只在显式补建时登记，不重置失败项。
	if req.Ensure && slices.ContainsFunc(states, func(state mpversion.ScreenshotState) bool { return state.ID == 0 }) {
		if !req.Visible() {
			return nil, mpversion.ErrScreenshotStale
		}
		if err := s.EnsureScreenshots(ctx, req.Key); err != nil {
			return nil, err
		}
	}
	if pos := req.RetryPosition; pos != 0 {
		if pos < 1 || pos > len(states) || states[pos-1].Status != "failed" {
			return nil, ErrScreenshotPosition
		}
		state := states[pos-1]
		if state.RetryLimited(time.Now()) {
			return nil, mpversion.ErrScreenshotCooldown
		}
		if !req.Visible() {
			return nil, mpversion.ErrScreenshotStale
		}
		if err := s.d.Screenshots.RetryScreenshot(ctx, state.ScreenshotJob); err != nil {
			return nil, err
		}
		states, err = s.d.Screenshots.ScreenshotStates(ctx, req.Key)
		if err != nil {
			return nil, err
		}
	}
	items := make([]ScreenshotItem, len(states))
	var files ScreenshotFiles
	for i, state := range states {
		if req.TenantID != 0 && state.TenantID != req.TenantID {
			return nil, mpversion.ErrScreenshotStale
		}
		items[i] = ScreenshotItem{Position: state.Position, Status: state.Status}
		if state.Status != "ready" {
			continue
		}
		if state.FileID <= 0 {
			return nil, mpversion.ErrScreenshotStale
		}
		if files == nil {
			files, err = s.d.ScreenshotFiles(ctx)
			if err != nil {
				return nil, errScreenshotSigning
			}
		}
		// 私有存储签发可能涉及外部 I/O；签发前和返回前都复核，撤权时丢弃整批地址。
		if err := s.d.Screenshots.CheckScreenshot(ctx, state.ScreenshotJob); err != nil {
			return nil, err
		}
		if !req.Visible() {
			return nil, mpversion.ErrScreenshotStale
		}
		// 单个私有文件签发失败不影响其他图；保留 ready，客户端只需重新读取地址。
		preview, fetch, signErr := files.BrowserURLs(ctx, state.FileID, ScreenshotDir(req.Key))
		if signErr == nil {
			items[i].PreviewURL, items[i].FetchURL = preview, fetch
		}
		if err := s.d.Screenshots.CheckScreenshot(ctx, state.ScreenshotJob); err != nil {
			return nil, err
		}
	}
	if !req.Visible() {
		return nil, mpversion.ErrScreenshotStale
	}
	return items, nil
}

// 审核结果已落库。限制辅助写入时间，不让登记失败引起微信重推；查看时仍可补建。
func (s *Service) enqueueScreenshots(ctx context.Context, key mpversion.ScreenshotKey) {
	ctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	if err := s.EnsureScreenshots(ctx, key); err != nil {
		s.d.Logger.Warn("mpdev: 未登记审核截图", "version_id", key.VersionID, "audit_id", key.AuditID)
	}
}

func (s *Service) fillAuditScreenshot(ctx context.Context, v *mpversion.Version, raw string, submitted int64) {
	if v.AuditEvidenceID != 0 && v.AuditEvidenceID != v.AuditID || raw != "" && v.AuditScreenshot != "" && raw != v.AuditScreenshot {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	// 只补缺失的提审依据，不用当前绑定替换旧快照。查询时间和已知提审时间均须晚于绑定。
	evidence := v.AuditEvidence
	if evidence.AuditBoundAt != nil && evidence.AuditSubmittedAt > 0 && !evidence.AuditScreenshotUnverified && v.AuditScreenshot != "" {
		return
	}
	b := s.screenshotBinding(ctx, v.AuthorizerAppID)
	if evidence.AuditTenantID != 0 || evidence.AuditBoundAt != nil {
		if evidence.AuditBoundAt == nil || !b.Equal(mpversion.ScreenshotBinding{TenantID: evidence.AuditTenantID, BoundAt: *evidence.AuditBoundAt}) {
			return
		}
	}
	now := time.Now().Unix()
	validTime := func(ts int64) bool { return ts > 0 && ts > b.BoundAt.Unix() && ts <= now }
	if submitted != 0 && !validTime(submitted) || evidence.AuditSubmittedAt != 0 && !validTime(evidence.AuditSubmittedAt) {
		return
	}
	if submitted != 0 && b.TenantID > 0 && !b.BoundAt.IsZero() {
		evidence.AuditEvidenceID = v.AuditID
		if evidence.AuditBoundAt == nil {
			evidence.AuditTenantID, evidence.AuditBoundAt = b.TenantID, &b.BoundAt
		}
		if evidence.AuditSubmittedAt == 0 {
			evidence.AuditSubmittedAt = submitted
		}
	}
	if len(mpversion.ScreenshotIDs(raw)) == 0 {
		raw = v.AuditScreenshot
	} else if v.AuditScreenshot == "" || evidence.AuditBoundAt != nil {
		evidence.AuditScreenshotUnverified = false
	}
	if raw == v.AuditScreenshot && evidence == v.AuditEvidence {
		return
	}
	key := screenshotKey(v)
	filled, err := s.d.Versions.FillAuditScreenshot(ctx, v, raw, evidence)
	if err != nil {
		s.d.Logger.Warn("mpdev: 未补写审核截图", "version_id", key.VersionID, "audit_id", key.AuditID)
	} else if filled && raw != "" && !evidence.AuditScreenshotUnverified {
		s.enqueueScreenshots(ctx, key)
	}
}
