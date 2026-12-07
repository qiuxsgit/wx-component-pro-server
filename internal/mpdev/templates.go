package mpdev

import (
	"context"
	"fmt"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

// 代码模板库是**服务商级**能力（用 component_access_token），不属于任何单个授权方 ——
// 所以它挂在管理端的「平台」区而不是账号区（设计 §6）。

// Drafts 拉草稿箱列表。
func (s *Service) Drafts(ctx context.Context) ([]wxopen.TemplateDraft, error) {
	token, err := s.d.ComponentToken.Token(ctx)
	if err != nil {
		return nil, fmt.Errorf("mpdev.Drafts 取服务商令牌: %w", err)
	}
	list, err := s.d.Wx.GetTemplateDraftList(ctx, token)
	if err != nil {
		return nil, fmt.Errorf("mpdev.Drafts 调微信: %w", err)
	}
	return list, nil
}

// Templates 拉代码模板库列表。templateType 传 -1 表示不带该筛选。
func (s *Service) Templates(ctx context.Context, templateType int) ([]wxopen.Template, error) {
	token, err := s.d.ComponentToken.Token(ctx)
	if err != nil {
		return nil, fmt.Errorf("mpdev.Templates 取服务商令牌: %w", err)
	}
	list, err := s.d.Wx.GetTemplateList(ctx, token, templateType)
	if err != nil {
		return nil, fmt.Errorf("mpdev.Templates 调微信: %w", err)
	}
	return list, nil
}

// AddTemplate 把草稿加入代码模板库。templateType：0 普通模板 / 1 标准模板。
func (s *Service) AddTemplate(ctx context.Context, draftID int64, templateType int) error {
	token, err := s.d.ComponentToken.Token(ctx)
	if err != nil {
		return fmt.Errorf("%w: mpdev.AddTemplate 取服务商令牌: %w", ErrTemplateAddNotSent, err)
	}
	if err := s.d.Wx.AddToTemplate(ctx, token, draftID, templateType); err != nil {
		return fmt.Errorf("mpdev.AddTemplate 调微信: %w", err)
	}
	s.d.Logger.Info("mpdev: 草稿已加入模板库", "draft_id", draftID, "template_type", templateType)
	return nil
}

// DeleteTemplate 从代码模板库删除一条模板。
func (s *Service) DeleteTemplate(ctx context.Context, templateID int64) error {
	token, err := s.d.ComponentToken.Token(ctx)
	if err != nil {
		return fmt.Errorf("mpdev.DeleteTemplate 取服务商令牌: %w", err)
	}
	if err := s.d.Wx.DeleteTemplate(ctx, token, templateID); err != nil {
		return fmt.Errorf("mpdev.DeleteTemplate 调微信: %w", err)
	}
	s.d.Logger.Info("mpdev: 模板已删除", "template_id", templateID)
	return nil
}
