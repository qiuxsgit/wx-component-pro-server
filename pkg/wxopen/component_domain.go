package wxopen

import (
	"context"
	"fmt"
	"net/url"
	"strings"
)

// ComponentDomains 保留微信的版本信息。nil 表示微信未返回该字段。
type ComponentDomains struct {
	Testing   []string `json:"testing"`
	Published []string `json:"published"`
	Invalid   []string `json:"invalid"`
}

type componentDomainResponse map[string]any

func (r componentDomainResponse) domains(key string) []string {
	value, ok := r[key].(string)
	if !ok {
		return nil
	}
	if value == "" {
		return []string{}
	}
	return strings.Split(value, ";")
}

// ModifyComponentDomains 查询或修改服务商域名。微信拒绝部分域名时同时返回无效项和错误。
func (c *Client) ModifyComponentDomains(ctx context.Context, token, kind, action string, domains []string, together bool) (*ComponentDomains, error) {
	var resp componentDomainResponse
	var path, field string
	switch kind {
	case "server":
		path, field = "/cgi-bin/component/modify_wxa_server_domain", "wxa_server_domain"
	case "business":
		path, field = "/cgi-bin/component/modify_wxa_jump_domain", "wxa_jump_h5_domain"
	default:
		return nil, fmt.Errorf("wxopen.ModifyComponentDomains: 未知域名类型 %q", kind)
	}
	body := map[string]any{"action": action}
	if action != "get" {
		body[field] = strings.Join(domains, ";")
		body["is_modify_published_together"] = together
	}
	err := c.PostJSON(ctx, path, url.Values{"access_token": {token}}, body, &resp)
	invalid := resp.domains("invalid_" + field)
	if err != nil && invalid == nil {
		return nil, err
	}
	return &ComponentDomains{
		Testing:   resp.domains("testing_" + field),
		Published: resp.domains("published_" + field),
		Invalid:   invalid,
	}, err
}

type DomainFile struct {
	FileName    string `json:"file_name"`
	FileContent string `json:"file_content"`
}

// DomainConfirmFile 获取服务商业务域名校验文件。
func (c *Client) DomainConfirmFile(ctx context.Context, token string) (*DomainFile, error) {
	var file DomainFile
	if err := c.PostJSON(ctx, "/cgi-bin/component/get_domain_confirmfile", url.Values{"access_token": {token}}, struct{}{}, &file); err != nil {
		return nil, err
	}
	return &file, nil
}
