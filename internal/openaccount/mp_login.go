package openaccount

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type MPLoginStore interface {
	Capture(context.Context, string) (Scope, Snapshot, error)
	SaveMP(context.Context, Scope, Snapshot, string, string) error
	RecordMPLogin(context.Context, Scope, string) error
}

func (s *Service) RecordMPLogin(ctx context.Context, sc Scope, openid string) error {
	return s.repo.RecordMPLogin(ctx, sc, openid)
}

// 一次性登录码已消费。统计与映射写入相互独立，均不能改变换码结果。
func CollectMPLogin(ctx context.Context, store MPLoginStore, sc Scope, snap Snapshot, result *wxopen.SessionResult, logger *slog.Logger) {
	if strings.TrimSpace(result.OpenID) == "" || strings.TrimSpace(result.SessionKey) == "" {
		return
	}
	write, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	err := store.RecordMPLogin(write, sc, result.OpenID)
	cancel()
	if err != nil {
		logger.Warn("小程序换码统计写入失败")
	}
	if snap.State != "bound" || strings.TrimSpace(result.UnionID) == "" {
		return
	}
	write, cancel = context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	if err := store.SaveMP(write, sc, snap, result.OpenID, result.UnionID); err != nil {
		logger.Warn("小程序身份映射写入失败")
	}
}
