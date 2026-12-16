package officialmenu

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

const (
	KindDefault     = "default"
	KindConditional = "conditional"
)

var ErrInvalidDraft = errors.New("菜单配置无效")

type Draft struct {
	ID               int64               `json:"id,string,omitempty"`
	Version          int64               `json:"version"`
	Name             string              `json:"name"`
	Kind             string              `json:"kind"`
	Button           []wxopen.MenuButton `json:"button"`
	MatchRule        *wxopen.MenuRule    `json:"matchrule,omitempty"`
	MenuID           wxopen.OfficialID   `json:"menuid,omitempty"`
	PublishedVersion int64               `json:"published_version,omitempty"`
	UpdatedBy        string              `json:"updated_by,omitempty"`
	UpdatedAt        time.Time           `json:"updated_at"`
}

func validate(d Draft, publish bool) error {
	switch d.Kind {
	case KindDefault:
		if d.MatchRule != nil {
			return fmt.Errorf("%w：默认菜单不能设置匹配条件", ErrInvalidDraft)
		}
	case KindConditional:
		rule := d.MatchRule
		if rule != nil {
			if rule.HasUnknownFields() {
				return fmt.Errorf("%w：包含不支持的匹配条件", ErrInvalidDraft)
			}
			if id := string(rule.TagID); id != "" && (id[0] < '1' || id[0] > '9' || strings.ContainsFunc(id, func(r rune) bool { return r < '0' || r > '9' })) {
				return fmt.Errorf("%w：粉丝标签 ID 必须为正整数", ErrInvalidDraft)
			}
			switch rule.ClientPlatformType {
			case "", "1", "2", "3":
			default:
				return fmt.Errorf("%w：客户端类型无效", ErrInvalidDraft)
			}
		}
		if publish && (rule == nil || rule.TagID == "" && rule.ClientPlatformType == "") {
			return fmt.Errorf("%w：请至少选择一项匹配条件", ErrInvalidDraft)
		}
	default:
		return fmt.Errorf("%w：菜单类型无效", ErrInvalidDraft)
	}

	if len(d.Button) > 3 || publish && len(d.Button) == 0 {
		return fmt.Errorf("%w：一级菜单需要 1 至 3 项", ErrInvalidDraft)
	}
	for i, button := range d.Button {
		if err := validateButton(button, false, publish); err != nil {
			return fmt.Errorf("%w：第 %d 个一级菜单%s", ErrInvalidDraft, i+1, err)
		}
	}
	return nil
}

func validateButton(button wxopen.MenuButton, child, publish bool) error {
	nameLimit := 16
	if child {
		nameLimit = 60
	}
	if len(button.Name) > nameLimit {
		return fmt.Errorf("名称最多 %d 字节", nameLimit)
	}
	if publish && strings.TrimSpace(button.Name) == "" {
		return errors.New("缺少名称")
	}
	if button.HasUnknownFields() {
		return errors.New("包含不支持的按钮字段")
	}
	if len(button.URL) > 1024 {
		return errors.New("网页链接最多 1024 字节")
	}
	if len(button.Key) > 128 {
		return errors.New("事件 Key 最多 128 字节")
	}
	if len(button.SubButton) > 0 {
		if child {
			return errors.New("已超过两级菜单")
		}
		if len(button.SubButton) > 5 {
			return errors.New("最多包含 5 个二级菜单")
		}
		if button.Type != "" {
			return errors.New("包含子菜单时不能设置动作")
		}
		for i, sub := range button.SubButton {
			if err := validateButton(sub, true, publish); err != nil {
				return fmt.Errorf("的第 %d 个二级菜单%s", i+1, err)
			}
		}
	}
	return validateButtonAction(button, publish)
}

func validateButtonAction(button wxopen.MenuButton, publish bool) error {
	action := button.Type
	var hasKey, hasURL, hasMiniProgram, hasMedia, hasArticle bool
	switch action {
	case "":
		if publish && len(button.SubButton) == 0 {
			return errors.New("缺少点击动作")
		}
	case "view":
		hasURL = true
	case "miniprogram":
		hasURL, hasMiniProgram = true, true
	case "media_id":
		hasMedia = true
	case "article_id", "article_view_limited":
		hasArticle = true
	case "click", "scancode_push", "scancode_waitmsg", "pic_sysphoto", "pic_photo_or_album", "pic_weixin", "location_select":
		hasKey = true
	default:
		return errors.New("包含不支持的点击动作")
	}
	if !hasKey && button.Key != "" || !hasURL && button.URL != "" ||
		!hasMiniProgram && (button.AppID != "" || button.PagePath != "") ||
		!hasMedia && button.MediaID != "" || !hasArticle && button.ArticleID != "" {
		return errors.New("包含与点击动作无关的字段")
	}
	if !publish {
		return nil
	}
	if hasURL {
		link, err := url.Parse(button.URL)
		if err != nil || link.Hostname() == "" || link.Scheme != "http" && link.Scheme != "https" {
			return errors.New("需要有效的 HTTP(S) 网页链接")
		}
	}
	if hasMiniProgram && (strings.TrimSpace(button.AppID) == "" || strings.TrimSpace(button.PagePath) == "") {
		return errors.New("缺少小程序 AppID 或页面路径")
	}
	if hasKey && strings.TrimSpace(button.Key) == "" {
		return errors.New("缺少事件 Key")
	}
	if hasMedia && strings.TrimSpace(string(button.MediaID)) == "" {
		return errors.New("缺少永久素材 ID")
	}
	if hasArticle && strings.TrimSpace(string(button.ArticleID)) == "" {
		return errors.New("缺少已发布图文 ID")
	}
	return nil
}
