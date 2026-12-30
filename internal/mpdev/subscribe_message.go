package mpdev

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type SubscribeClient interface {
	SubscribeCategories(context.Context, string) (wxopen.SubscribeList[wxopen.SubscribeCategory], error)
	PublicTemplates(context.Context, string, int, int, int) (wxopen.SubscribeList[wxopen.PublicTemplate], error)
	TemplateKeywords(context.Context, string, string) (wxopen.SubscribeList[wxopen.TemplateKeyword], error)
	SubscribeTemplates(context.Context, string) (wxopen.SubscribeList[wxopen.SubscribeTemplate], error)
	AddSubscribeTemplate(context.Context, string, string, []int, string) (string, error)
	DeleteSubscribeTemplate(context.Context, string, string) error
	SendSubscribeMessage(context.Context, string, wxopen.SubscribeMessage) error
}

type AddSubscribeInput struct {
	TID       string `json:"tid"`
	KidList   []int  `json:"kid_list"`
	SceneDesc string `json:"scene_desc"`
}

type SubscribeTemplateID struct {
	TemplateID string `json:"template_id"`
}

type SubscribeMessage = wxopen.SubscribeMessage
type MessageValue = wxopen.MessageValue
type MessageResult struct {
	Accepted bool `json:"accepted"`
}

var (
	ErrSubscribeInput       = errors.New("请检查订阅消息参数")
	ErrMessageResultUnknown = errors.New("微信处理结果未知，请先核实，避免重复提交")
	errSubscribeToken       = errors.New("无法获取小程序授权凭证")
	publicID                = regexp.MustCompile(`^[1-9][0-9]*$`)
	messageID               = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
	messageField            = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]*$`)
)

// 只在微信明确拒绝令牌后重新取一次，重试与首次调用执行相同的权限检查。
func subscribeCall[T any](ctx context.Context, s *Service, app string, check func() error, call func(string) (T, error)) (T, error) {
	var zero T
	for attempt := 0; ; attempt++ {
		token, _, err := s.profileToken(ctx, app, 18)
		if err != nil {
			if errors.Is(err, ErrNotMiniProgram) || errors.Is(err, authorizer.ErrNeedReauth) || errors.Is(err, ErrAuditCategoryPermission) || errors.Is(err, authorizer.ErrNotFound) {
				return zero, err
			}
			return zero, errSubscribeToken
		}
		if check != nil {
			if err := check(); err != nil {
				return zero, err
			}
		}
		result, err := call(token)
		if attempt == 0 && wxopen.IsTokenInvalid(err) {
			if s.d.InvalidateToken(ctx, app) != nil {
				return zero, errSubscribeToken
			}
			continue
		}
		var api *wxopen.APIError
		if errors.As(err, &api) {
			return zero, &wxopen.APIError{ErrCode: api.ErrCode}
		}
		if err != nil {
			if check != nil {
				return zero, ErrMessageResultUnknown
			}
			return zero, wxopen.ErrSubscribeResponse
		}
		return result, nil
	}
}

func (s *Service) SubscribeCategories(ctx context.Context, app string) (wxopen.SubscribeList[wxopen.SubscribeCategory], error) {
	return subscribeCall(ctx, s, app, nil, func(token string) (wxopen.SubscribeList[wxopen.SubscribeCategory], error) {
		return s.d.Subscribe.SubscribeCategories(ctx, token)
	})
}

func (s *Service) PublicTemplates(ctx context.Context, app string, category, start, limit int) (wxopen.SubscribeList[wxopen.PublicTemplate], error) {
	if category <= 0 || start < 0 || limit < 1 || limit > 30 {
		return wxopen.SubscribeList[wxopen.PublicTemplate]{}, ErrSubscribeInput
	}
	return subscribeCall(ctx, s, app, nil, func(token string) (wxopen.SubscribeList[wxopen.PublicTemplate], error) {
		return s.d.Subscribe.PublicTemplates(ctx, token, category, start, limit)
	})
}

func (s *Service) TemplateKeywords(ctx context.Context, app, tid string) (wxopen.SubscribeList[wxopen.TemplateKeyword], error) {
	if !publicID.MatchString(tid) {
		return wxopen.SubscribeList[wxopen.TemplateKeyword]{}, ErrSubscribeInput
	}
	return subscribeCall(ctx, s, app, nil, func(token string) (wxopen.SubscribeList[wxopen.TemplateKeyword], error) {
		return s.d.Subscribe.TemplateKeywords(ctx, token, tid)
	})
}

func (s *Service) SubscribeTemplates(ctx context.Context, app string) (wxopen.SubscribeList[wxopen.SubscribeTemplate], error) {
	return subscribeCall(ctx, s, app, nil, func(token string) (wxopen.SubscribeList[wxopen.SubscribeTemplate], error) {
		return s.d.Subscribe.SubscribeTemplates(ctx, token)
	})
}

func (s *Service) AddSubscribeTemplate(ctx context.Context, app string, in AddSubscribeInput, check func() error) (SubscribeTemplateID, error) {
	scene := strings.TrimSpace(in.SceneDesc)
	if !publicID.MatchString(in.TID) || len(in.KidList) < 2 || len(in.KidList) > 5 || scene == "" || utf8.RuneCountInString(scene) > 15 {
		return SubscribeTemplateID{}, ErrSubscribeInput
	}
	for i, k := range in.KidList {
		if k <= 0 || slices.Contains(in.KidList[:i], k) {
			return SubscribeTemplateID{}, ErrSubscribeInput
		}
	}
	if check == nil {
		return SubscribeTemplateID{}, ErrSubscribeInput
	}
	return subscribeCall(ctx, s, app, check, func(token string) (SubscribeTemplateID, error) {
		id, err := s.d.Subscribe.AddSubscribeTemplate(ctx, token, in.TID, in.KidList, scene)
		if err == nil && !messageID.MatchString(id) {
			return SubscribeTemplateID{}, ErrMessageResultUnknown
		}
		return SubscribeTemplateID{id}, err
	})
}

func (s *Service) DeleteSubscribeTemplate(ctx context.Context, app string, in SubscribeTemplateID, check func() error) error {
	if !messageID.MatchString(in.TemplateID) || check == nil {
		return ErrSubscribeInput
	}
	_, err := subscribeCall(ctx, s, app, check, func(token string) (struct{}, error) {
		return struct{}{}, s.d.Subscribe.DeleteSubscribeTemplate(ctx, token, in.TemplateID)
	})
	return err
}

func validMessagePage(page string) bool {
	if page == "" {
		return true
	}
	u, err := url.Parse(page)
	if err != nil || u.IsAbs() || u.Host != "" || u.Fragment != "" || strings.ContainsAny(u.Path, ":\\ \r\n\t") {
		return false
	}
	for _, part := range strings.Split(strings.TrimPrefix(u.Path, "/"), "/") {
		if part == "" || part == ".." || part == "." {
			return false
		}
	}
	return true
}

func (s *Service) SendSubscribeMessage(ctx context.Context, app string, in SubscribeMessage, check func() error) (MessageResult, error) {
	if in.MiniprogramState == "" {
		in.MiniprogramState = "formal"
	}
	if in.Lang == "" {
		in.Lang = "zh_CN"
	}
	if !messageID.MatchString(in.ToUser) || !messageID.MatchString(in.TemplateID) || len(in.Data) == 0 || !validMessagePage(in.Page) ||
		!slices.Contains([]string{"formal", "trial", "developer"}, in.MiniprogramState) || !slices.Contains([]string{"zh_CN", "en_US", "zh_HK", "zh_TW"}, in.Lang) {
		return MessageResult{}, ErrSubscribeInput
	}
	for field, v := range in.Data {
		if !messageField.MatchString(field) || strings.TrimSpace(v.Value) == "" {
			return MessageResult{}, ErrSubscribeInput
		}
	}
	if check == nil {
		return MessageResult{}, ErrSubscribeInput
	}
	return subscribeCall(ctx, s, app, check, func(token string) (MessageResult, error) {
		err := s.d.Subscribe.SendSubscribeMessage(ctx, token, in)
		return MessageResult{Accepted: err == nil}, err
	})
}
