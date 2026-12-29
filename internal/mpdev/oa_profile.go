package mpdev

import (
	"context"
	"errors"
	"slices"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

var (
	ErrOAProfileWriteDenied = errors.New("公众号资料写入前归属复核未通过")
	ErrNotOfficialAccount   = errors.New("请选择公众号或服务号")
	ErrOAProfilePermission  = errors.New("请同步微信资料，确认已授权公众号账号服务权限（权限集 3），如未授权请重新授权")
)

// 订阅号和服务号共用账号服务权限。小程序专属操作仍由 profileToken 校验。
func (s *Service) oaProfileToken(ctx context.Context, id string) (string, *authorizer.Profile, error) {
	p, err := s.d.Profiles.GetProfile(ctx, id)
	if err != nil {
		return "", nil, err
	}
	if p.AccountType != 1 {
		return "", nil, ErrNotOfficialAccount
	}
	if p.AuthStatus != authorizer.AuthStatusAuthorized {
		return "", nil, authorizer.ErrNeedReauth
	}
	if !slices.Contains(p.FuncIDs, 3) {
		return "", nil, ErrOAProfilePermission
	}
	token, err := s.d.AuthToken.Token(ctx, id)
	return token, p, err
}

func (s *Service) OABasicInfo(ctx context.Context, id string) (*wxopen.MPBasicInfo, error) {
	token, p, err := s.oaProfileToken(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.readProfile(ctx, id, token, p)
}

func (s *Service) SetOAAvatar(ctx context.Context, id string, image ProfileImage, canWrite func() bool) error {
	token, _, err := s.oaProfileToken(ctx, id)
	if err != nil {
		return err
	}
	return s.uploadAvatar(ctx, token, image, canWrite)
}

func (s *Service) SetOASignature(ctx context.Context, id, signature string, canWrite func() bool) error {
	token, _, err := s.oaProfileToken(ctx, id)
	if err != nil {
		return err
	}
	if !canWrite() {
		return ErrOAProfileWriteDenied
	}
	return s.d.Wx.SetMPSignature(ctx, token, signature)
}
