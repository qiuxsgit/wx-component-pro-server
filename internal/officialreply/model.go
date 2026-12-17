// Package officialreply 按公众号匹配有序规则，生成微信被动回复。
package officialreply

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"unicode/utf8"
)

type Config struct {
	Version int    `json:"version"`
	Enabled bool   `json:"enabled"`
	Rules   []Rule `json:"rules"`
}

type Rule struct {
	Name     string   `json:"name"`
	Enabled  bool     `json:"enabled"`
	Trigger  string   `json:"trigger"`
	Keywords []string `json:"keywords,omitempty"`
	Reply    Reply    `json:"reply"`
}

type Reply struct {
	Type        string `json:"type"`
	Content     string `json:"content,omitempty"`
	MediaID     string `json:"media_id,omitempty"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	URL         string `json:"url,omitempty"`
	PicURL      string `json:"pic_url,omitempty"`
}

func (c Config) Validate() error {
	if c.Rules == nil || len(c.Rules) > 100 {
		return errors.New("请提交完整的规则列表，最多 100 条")
	}
	for i := range c.Rules {
		if err := c.Rules[i].validate(); err != nil {
			return fmt.Errorf("第 %d 条规则：%w", i+1, err)
		}
	}
	return nil
}

func (r *Rule) validate() error {
	r.Name = strings.TrimSpace(r.Name)
	if r.Name == "" || utf8.RuneCountInString(r.Name) > 40 {
		return errors.New("请填写 40 字以内的名称")
	}
	switch r.Trigger {
	case "exact", "contains", "prefix", "click", "scan":
		if len(r.Keywords) == 0 || len(r.Keywords) > 20 {
			return errors.New("请填写 1 至 20 个关键词或事件值")
		}
		for i, k := range r.Keywords {
			k = strings.TrimSpace(k)
			if k == "" || utf8.RuneCountInString(k) > 128 {
				return errors.New("每个关键词或事件值需填写 1 至 128 字")
			}
			r.Keywords[i] = k
		}
	case "subscribe", "image", "voice", "video", "location", "link":
		r.Keywords = nil
	default:
		return errors.New("请选择触发条件")
	}
	b := r.Reply
	switch b.Type {
	case "text":
		if strings.TrimSpace(b.Content) == "" || len(b.Content) > 2048 {
			return errors.New("请填写 2048 字节以内的回复内容")
		}
		r.Reply = Reply{Type: b.Type, Content: b.Content}
	case "image", "voice", "video":
		id := strings.TrimSpace(b.MediaID)
		if id == "" || len(id) > 256 {
			return errors.New("请填写有效的素材 media_id")
		}
		r.Reply = Reply{Type: b.Type, MediaID: id}
	case "news":
		b.Title = strings.TrimSpace(b.Title)
		if b.Title == "" || utf8.RuneCountInString(b.Title) > 64 || utf8.RuneCountInString(b.Description) > 256 {
			return errors.New("请填写 64 字以内的标题和 256 字以内的摘要")
		}
		if !webURL(b.URL) || (b.PicURL != "" && !webURL(b.PicURL)) {
			return errors.New("图文链接和封面地址应为有效的 HTTP 或 HTTPS 地址")
		}
		r.Reply = Reply{Type: b.Type, Title: b.Title, Description: b.Description, URL: b.URL, PicURL: b.PicURL}
	default:
		return errors.New("请选择回复类型")
	}
	return nil
}

func webURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && len(s) <= 2048 && (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != "" && u.User == nil
}
