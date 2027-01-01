package mpdev

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpversion"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

const versionLockTTL = time.Minute

// 微信的提审、发布均不接受目标记录 ID。按账号串行化版本写操作，读操作不受影响。
func (s *Service) lockVersion(ctx context.Context, appID string) (context.Context, func(), error) {
	key, owner := "wxcp:mp:version:"+appID, rand.Text()
	ok, err := s.d.Cache.SetNX(ctx, key, owner, versionLockTTL)
	if err != nil {
		return nil, nil, err
	}
	if !ok {
		return nil, nil, ErrVersionBusy
	}
	op, cancel := context.WithTimeout(ctx, 30*time.Second)
	return op, func() {
		cancel()
		cleanup, done := context.WithTimeout(context.Background(), 2*time.Second)
		defer done()
		if err := s.d.Cache.ReleaseLock(cleanup, key, owner); err != nil {
			s.d.Logger.Error("释放小程序版本锁失败", "appid", appID, "err", err)
		}
	}, nil
}

func (s *Service) SetAutoRelease(ctx context.Context, appID string, id, auditID int64, enabled bool) (*mpversion.Version, error) {
	ctx, unlock, err := s.lockVersion(ctx, appID)
	if err != nil {
		return nil, err
	}
	defer unlock()
	v, err := latestOrNil(s.d.Versions.LatestByStage(ctx, appID, mpversion.StageAuditing))
	if err != nil {
		return nil, err
	}
	if v == nil || v.ID != id || v.AuditID != auditID || auditID == 0 {
		return nil, ErrVersionChanged
	}
	if v.AutoRelease == enabled {
		return v, nil
	}
	v.AutoRelease = enabled
	if err := s.d.Versions.Update(ctx, v); err != nil {
		return nil, err
	}
	return v, nil
}

// recordAudit 合并同步和回调的终态写入。只有首次通过且已开启的审核单能进入 running。
func (s *Service) recordAudit(ctx context.Context, row *mpversion.Version, stage, reason, screenshot string, at time.Time) (bool, error) {
	row.Stage = stage
	row.AuditReason = reason
	row.AuditScreenshot = screenshot
	row.AuditedAt = &at
	if stage == mpversion.StageAuditOK && row.AutoRelease {
		row.AutoReleaseStatus = mpversion.AutoRunning
	}
	applied, err := s.d.Versions.FinishAudit(ctx, row)
	if err == nil && applied && stage == mpversion.StageAuditFail && !row.AuditScreenshotUnverified && len(mpversion.ScreenshotIDs(screenshot)) > 0 {
		s.enqueueScreenshots(ctx, screenshotKey(row))
	}
	return applied, err
}

// 调用者已持有账号锁；回调将锁交给后台发布，同步则等发布完成。
func (s *Service) autoRelease(ctx context.Context, v *mpversion.Version, token, source string) error {
	err := s.publish(ctx, v, token, true)
	s.d.Logger.Info("小程序自动发布", "appid", v.AuthorizerAppID, "version_id", v.ID, "audit_id", v.AuditID, "source", source, "status", v.AutoReleaseStatus, "failed", err != nil)
	if errors.Is(err, ErrReleaseSave) {
		return err
	}
	return nil
}

func (s *Service) publish(ctx context.Context, v *mpversion.Version, token string, auto bool) error {
	// 微信调用和结果落库分别限时，避免网络超时或者客户端离开导致无法保存结果。
	ctx = context.WithoutCancel(ctx)
	call, cancel := context.WithTimeout(ctx, 15*time.Second)
	// 手动同步和手动发布复用查单令牌，回调到实际发布时才需要取令牌。
	var err error
	if token == "" {
		token, err = s.miniProgramToken(call, v.AuthorizerAppID)
	}
	if err == nil {
		err = s.d.Wx.Release(call, token)
	}
	cancel()
	save, done := context.WithTimeout(ctx, 5*time.Second)
	defer done()
	if err != nil {
		if auto {
			v.AutoReleaseStatus = mpversion.AutoFailed
			v.AutoReleaseError = mpversion.ReleaseUnknown
			var apiErr *wxopen.APIError
			if token == "" {
				v.AutoReleaseError = "获取小程序令牌失败，未发起发布"
			} else if errors.As(err, &apiErr) {
				reason := []rune(fmt.Sprintf("微信接口返回错误：%d %s", apiErr.ErrCode, apiErr.ErrMsg))
				v.AutoReleaseError = string(reason[:min(len(reason), 512)])
			}
			if saveErr := s.d.Versions.Update(save, v); saveErr != nil {
				s.d.Logger.Error("保存自动发布失败原因失败", "appid", v.AuthorizerAppID, "audit_id", v.AuditID, "err", saveErr)
			}
		}
		return fmt.Errorf("mpdev.Release 调微信: %w", err)
	}
	next := *v
	now := time.Now()
	next.Stage = mpversion.StageReleased
	next.ReleasedAt = &now
	next.UpdatedAt = now
	if auto {
		next.AutoReleaseStatus = mpversion.AutoSuccess
	}
	if err := s.d.Versions.MarkReleased(save, &next, fmt.Sprintf("被 %s 顶替", displayVersion(v))); err != nil {
		s.d.Logger.Error("微信已发布，本地记账失败，请核对线上版本", "appid", v.AuthorizerAppID, "version_id", v.ID, "audit_id", v.AuditID, "err", err)
		return ErrReleaseSave
	}
	*v = next
	return nil
}

func (s *Service) recoverRunning(ctx context.Context, appID string) error {
	v, err := latestOrNil(s.d.Versions.LatestByStage(ctx, appID, mpversion.StageAuditOK))
	if err != nil {
		return err
	}
	if v == nil || v.AutoReleaseStatus != mpversion.AutoRunning || time.Since(v.UpdatedAt) < versionLockTTL {
		return nil
	}
	v.AutoReleaseStatus = mpversion.AutoFailed
	v.AutoReleaseError = mpversion.ReleaseUnknown
	return s.d.Versions.Update(ctx, v)
}
