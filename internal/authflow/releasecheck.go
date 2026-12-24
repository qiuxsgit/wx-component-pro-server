package authflow

import (
	"context"
	"errors"
	"fmt"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

// ReplyReleaseCheck 只使用本次兑换返回的令牌，不写正式授权库和认领缓存。
func (s *Service) ReplyReleaseCheck(ctx context.Context, appID, openID, code string) error {
	auth, err := callWithComponentToken(ctx, s.comp, "全网发布检测", func(ctx context.Context, token string) (*wxopen.AuthResult, error) {
		return s.wx.QueryAuth(ctx, token, s.componentAppID, code)
	})
	if err != nil {
		return releaseCheckError("兑换授权码", err)
	}
	if auth.AuthorizerAppID != appID {
		return errors.New("全网发布检测：授权账号不匹配")
	}
	if auth.AccessToken == "" {
		return errors.New("全网发布检测：未返回授权方令牌")
	}
	if err := s.wx.SendCustomText(ctx, auth.AccessToken, openID, code+"_from_api"); err != nil {
		return releaseCheckError("发送客服消息", err)
	}
	return nil
}

// 微信 errmsg 可能回显授权码或令牌，流水和日志只记录阶段与错误码。
func releaseCheckError(stage string, err error) error {
	var apiErr *wxopen.APIError
	if errors.As(err, &apiErr) {
		return fmt.Errorf("全网发布检测：%s失败，errcode=%d", stage, apiErr.ErrCode)
	}
	return fmt.Errorf("全网发布检测：%s失败", stage)
}
