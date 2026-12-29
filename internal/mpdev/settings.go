package mpdev

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

// 合法的域名修改动作。
const (
	DomainActionAdd    = "add"
	DomainActionDelete = "delete"
	DomainActionSet    = "set"
	DomainActionGet    = "get"
)

// ValidDomainAction 判断动作是否合法。非法动作要在打微信之前挡掉——
// 微信对未知 action 的报错含糊，看不出是哪一步错了。
func ValidDomainAction(a string) bool {
	switch a {
	case DomainActionAdd, DomainActionDelete, DomainActionSet, DomainActionGet:
		return true
	default:
		return false
	}
}

// BusinessDomains 原样保留微信未返回的列表，不能把其他来源的生效域名当作服务商配置。
func (s *Service) BusinessDomains(ctx context.Context, appID string) (*wxopen.BusinessDomainSettings, error) {
	token, err := s.miniProgramToken(ctx, appID)
	if err != nil {
		return nil, err
	}
	settings, err := s.d.Wx.BusinessDomains(ctx, token)
	if err != nil {
		return nil, domainAPIError(err, token, nil)
	}
	return settings, nil
}

// ChangeBusinessDomains 只提交明确的增删项，首次新增也无需已有配置。
func (s *Service) ChangeBusinessDomains(ctx context.Context, appID, action string, domains []string) error {
	if action != DomainActionAdd && action != DomainActionDelete {
		return fmt.Errorf("%w：仅支持 add 或 delete", ErrDomainInvalid)
	}
	if len(domains) == 0 || len(domains) > 300 {
		return fmt.Errorf("%w：请提交 1 至 300 个业务域名", ErrDomainInvalid)
	}
	for _, domain := range domains {
		host, ok := strings.CutPrefix(strings.ToLower(domain), "https://")
		if !ok || !validComponentDomain("business", host) {
			return fmt.Errorf("%w：请使用不带端口和路径的 HTTPS 业务域名", ErrDomainInvalid)
		}
	}
	token, err := s.miniProgramToken(ctx, appID)
	if err != nil {
		return err
	}
	if err := s.d.Wx.ChangeBusinessDomains(ctx, token, action, domains); err != nil {
		if isAPIError(err) {
			return domainAPIError(err, token, nil)
		}
		return ErrDomainUnknown
	}
	return nil
}

// Domains 取「已配置」与「已生效」两份服务器域名。
//
// 微信根据提交和发布情况更新生效列表，结果也可能包含其他配置来源。
func (s *Service) Domains(ctx context.Context, appID string) (*DomainSettings, error) {
	token, err := s.miniProgramToken(ctx, appID)
	if err != nil {
		return nil, err
	}

	configured, err := s.d.Wx.ModifyDomain(ctx, token, DomainActionGet, wxopen.Domains{})
	if err != nil {
		return nil, fmt.Errorf("mpdev.Domains 取已配置域名: %w", err)
	}

	out := &DomainSettings{Configured: configured}

	// 没发布过代码时这个接口会回 errcode，不该让整页失败。
	effective, err := s.d.Wx.GetEffectiveDomain(ctx, token)
	switch {
	case err == nil:
		out.Effective = effective
	case isAPIError(err):
		s.d.Logger.Info("mpdev: 微信生效域名查询未成功", "appid", appID, "err", err)
	default:
		return nil, fmt.Errorf("mpdev.Domains 取生效域名: %w", err)
	}
	return out, nil
}

// SetDomains 修改服务器域名，返回修改后的全量配置。
func (s *Service) SetDomains(
	ctx context.Context, appID, action string, d wxopen.Domains,
) (*wxopen.Domains, error) {
	if !ValidDomainAction(action) {
		return nil, fmt.Errorf("mpdev.SetDomains: 非法 action %q", action)
	}
	token, err := s.miniProgramToken(ctx, appID)
	if err != nil {
		return nil, err
	}

	if action == DomainActionSet {
		current, err := s.d.Wx.ModifyDomain(ctx, token, DomainActionGet, wxopen.Domains{})
		if err != nil {
			return nil, fmt.Errorf("mpdev.SetDomains 读当前域名: %w", err)
		}
		d.UDPDomain = current.UDPDomain
		d.TCPDomain = current.TCPDomain
	}
	out, err := s.d.Wx.ModifyDomain(ctx, token, action, d)
	if err != nil {
		return nil, fmt.Errorf("mpdev.SetDomains 调微信: %w", err)
	}
	s.d.Logger.Info("mpdev: 已修改服务器域名", "appid", appID, "action", action)
	return out, nil
}

// Privacy 取指定版本的隐私协议配置。
func (s *Service) Privacy(ctx context.Context, appID string, version int) (*wxopen.PrivacySetting, error) {
	token, err := s.miniProgramToken(ctx, appID)
	if err != nil {
		return nil, err
	}
	ps, err := s.d.Wx.GetPrivacySettingForVersion(ctx, token, version)
	if err != nil {
		return nil, fmt.Errorf("mpdev.Privacy 调微信: %w", err)
	}
	return ps, nil
}

func (s *Service) UploadPrivacyFile(ctx context.Context, appID, filename string, file io.Reader, canWrite func() bool) (string, error) {
	token, err := s.miniProgramToken(ctx, appID)
	if err != nil {
		return "", err
	}
	if !canWrite() {
		return "", ErrPrivacyWriteDenied
	}
	return s.d.Wx.UploadPrivacyFile(ctx, token, filename, file)
}

var (
	ErrPrivacyWriteDenied = errors.New("隐私指引写入前归属复核未通过")
	ErrPrivacyReadback    = errors.New("微信已接收隐私指引，暂时无法读取最新配置")
	ErrPrivacyItems       = errors.New("请检查隐私条目，信息类型不能重复，微信检测到的类型和每项用途都必须填写")
)

// SetPrivacy 写隐私协议配置。
//
// [重要] 微信的 setprivacysetting 是**全量覆盖**：setting_list 漏传等于删除。
// 所以本方法先读一次当前配置，调用方没传 items 时用现有的补上 ——
// 让"只想改个联系邮箱"这种最常见的操作不至于把整份隐私类型说明清空。
func (s *Service) SetPrivacy(
	ctx context.Context, appID string, owner wxopen.PrivacyOwnerSetting, items []wxopen.PrivacySettingItem, canWrite func() bool,
) (*wxopen.PrivacySetting, error) {
	token, err := s.miniProgramToken(ctx, appID)
	if err != nil {
		return nil, err
	}

	cur, err := s.d.Wx.GetPrivacySettingForVersion(ctx, token, wxopen.PrivacyDevelopment)
	if err != nil {
		return nil, fmt.Errorf("mpdev.SetPrivacy 读当前配置: %w", err)
	}
	if items == nil {
		items = append([]wxopen.PrivacySettingItem{}, cur.SettingList...)
	} else {
		seen := make(map[string]bool, len(items))
		for i := range items {
			key := strings.TrimSpace(items[i].PrivacyKey)
			items[i].PrivacyKey = key
			items[i].PrivacyText = strings.TrimSpace(items[i].PrivacyText)
			if key == "" || seen[key] || items[i].PrivacyText == "" {
				return nil, ErrPrivacyItems
			}
			seen[key] = true
		}
		for _, key := range cur.PrivacyList {
			if !seen[key] {
				return nil, ErrPrivacyItems
			}
		}
	}

	// 取令牌和读取开发版期间账号可能移出工作空间，写入前再复核。
	if !canWrite() {
		return nil, ErrPrivacyWriteDenied
	}
	if err := s.d.Wx.SetPrivacySetting(ctx, token, owner, items, cur.SDKPrivacy); err != nil {
		return nil, fmt.Errorf("mpdev.SetPrivacy 调微信: %w", err)
	}
	s.d.Logger.Info("mpdev: 已更新隐私协议配置", "appid", appID)

	// 回读一次再返回：微信会补齐 privacy_label 之类的派生字段，
	// 直接把入参回显会让界面显示的与微信侧存的不一致。
	ps, err := s.d.Wx.GetPrivacySettingForVersion(ctx, token, wxopen.PrivacyDevelopment)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrPrivacyReadback, err)
	}
	return ps, nil
}
