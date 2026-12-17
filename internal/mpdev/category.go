package mpdev

import (
	"context"
	"errors"
	"io"
	"slices"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

var (
	ErrCategoryPermission      = errors.New("请同步账号资料，确认小程序已授权基本信息设置权限（权限集 30）")
	ErrAuditCategoryPermission = errors.New("请同步账号资料，确认小程序已授权小程序开发与数据分析权限（权限集 18）")
)

func (s *Service) categoryToken(ctx context.Context, appID string, permission int) (string, error) {
	p, err := s.d.Profiles.GetProfile(ctx, appID)
	if err != nil {
		return "", err
	}
	if p.AccountType != accountTypeMiniProgram {
		return "", ErrNotMiniProgram
	}
	if !slices.Contains(p.FuncIDs, permission) {
		if permission == 18 {
			return "", ErrAuditCategoryPermission
		}
		return "", ErrCategoryPermission
	}
	return s.d.AuthToken.Token(ctx, appID)
}

func (s *Service) Categories(ctx context.Context, appID string) (*wxopen.CategoryList, error) {
	token, err := s.categoryToken(ctx, appID, 30)
	if err != nil {
		return nil, err
	}
	return s.d.Wx.Categories(ctx, token)
}

func (s *Service) CategoryOptions(ctx context.Context, appID string) ([]wxopen.CategoryOption, error) {
	token, err := s.categoryToken(ctx, appID, 30)
	if err != nil {
		return nil, err
	}
	return s.d.Wx.CategoryOptions(ctx, token)
}

func (s *Service) AuditCategories(ctx context.Context, appID string) ([]wxopen.AuditCategory, error) {
	token, err := s.categoryToken(ctx, appID, 18)
	if err != nil {
		return nil, err
	}
	return s.d.Wx.AuditCategories(ctx, token)
}

func (s *Service) ChangeCategory(ctx context.Context, appID, action string, in wxopen.CategoryInput) error {
	token, err := s.categoryToken(ctx, appID, 30)
	if err != nil {
		return err
	}
	return s.d.Wx.ChangeCategory(ctx, token, action, in)
}

func (s *Service) UploadCategoryFile(ctx context.Context, appID, name string, file io.Reader) (string, error) {
	token, err := s.categoryToken(ctx, appID, 30)
	if err != nil {
		return "", err
	}
	return s.d.Wx.UploadCategoryFile(ctx, token, name, file)
}
