package wxopen

import (
	"context"
	"errors"
	"net/url"
)

// 代码模板库（服务商级，能力清单 §1.4.1–1.4.4）。
//
// [重要] 这四个接口用的是 **component_access_token**，但查询键名是 `access_token`
// 而不是 `component_access_token` —— 这与 /cgi-bin/component/* 那一族刚好相反
// （那族的键名才是 component_access_token）。传错键名的表现是 41001「缺少 access_token」
// 或 40001，很容易被误判成令牌过期而去做无效的作废重取。
const (
	pathTemplateDraftList = "/wxa/gettemplatedraftlist"
	pathAddToTemplate     = "/wxa/addtotemplate"
	pathTemplateList      = "/wxa/gettemplatelist"
	pathDeleteTemplate    = "/wxa/deletetemplate"
)

// TemplateDraft 是草稿箱里的一条草稿。
type TemplateDraft struct {
	CreateTime  int64  `json:"create_time"`
	UserVersion string `json:"user_version"`
	UserDesc    string `json:"user_desc"`
	DraftID     int64  `json:"draft_id"`
	// SourceMiniprogramAppID / SourceMiniprogram 指向草稿来自哪个小程序开发者。
	SourceMiniprogramAppID string `json:"source_miniprogram_appid"`
	SourceMiniprogram      string `json:"source_miniprogram"`
	Developer              string `json:"developer"`
}

// Template 是代码模板库里的一条模板。
type Template struct {
	CreateTime             int64  `json:"create_time"`
	UserVersion            string `json:"user_version"`
	UserDesc               string `json:"user_desc"`
	TemplateID             int64  `json:"template_id"`
	DraftID                *int64 `json:"draft_id"`
	SourceMiniprogramAppID string `json:"source_miniprogram_appid"`
	SourceMiniprogram      string `json:"source_miniprogram"`
	Developer              string `json:"developer"`
	// TemplateType：0 普通模板 / 1 标准模板。
	TemplateType int    `json:"template_type"`
	AuditStatus  int    `json:"audit_status"`
	Reason       string `json:"reason"`
}

// GetTemplateDraftList 拉草稿箱列表。
func (c *Client) GetTemplateDraftList(ctx context.Context, componentToken string) ([]TemplateDraft, error) {
	q := url.Values{"access_token": {componentToken}}
	var resp struct {
		DraftList []TemplateDraft `json:"draft_list"`
	}
	if err := c.GetJSON(ctx, pathTemplateDraftList, q, &resp); err != nil {
		return nil, err
	}
	return resp.DraftList, nil
}

// AddToTemplate 把一条草稿加入代码模板库。
// templateType：0 普通模板 / 1 标准模板。
func (c *Client) AddToTemplate(ctx context.Context, componentToken string, draftID int64, templateType int) error {
	q := url.Values{"access_token": {componentToken}}
	body := struct {
		DraftID      int64 `json:"draft_id"`
		TemplateType int   `json:"template_type"`
	}{DraftID: draftID, TemplateType: templateType}
	var resp struct {
		ErrCode *int `json:"errcode"`
	}
	if err := c.PostJSON(ctx, pathAddToTemplate, q, body, &resp); err != nil {
		return err
	}
	if resp.ErrCode == nil {
		return errors.New("微信入库响应缺少 errcode")
	}
	return nil
}

// GetTemplateList 拉代码模板库列表。
// templateType 为 -1 表示不带该参数（微信按默认返回普通模板）。
func (c *Client) GetTemplateList(ctx context.Context, componentToken string, templateType int) ([]Template, error) {
	q := url.Values{"access_token": {componentToken}}
	if templateType >= 0 {
		q.Set("template_type", itoa(templateType))
	}
	var resp struct {
		TemplateList []struct {
			Template
			ID *int64 `json:"template_id"`
		} `json:"template_list"`
	}
	if err := c.GetJSON(ctx, pathTemplateList, q, &resp); err != nil {
		return nil, err
	}
	if resp.TemplateList == nil {
		return nil, errors.New("微信模板列表响应缺少有效的 template_list")
	}
	list := make([]Template, 0, len(resp.TemplateList))
	for _, entry := range resp.TemplateList {
		if entry.ID == nil || *entry.ID < 0 {
			return nil, errors.New("微信模板列表条目缺少有效的 template_id")
		}
		entry.TemplateID = *entry.ID
		list = append(list, entry.Template)
	}
	return list, nil
}

// DeleteTemplate 从代码模板库删除一条模板。
//
// [重要] template_id 以**字符串**发送，这是微信文档给的形态。
// 发成数字在部分模板 ID 上会被拒（微信侧对该字段的解析不对称），
// 而这个接口一旦发错只会得到一句 errcode，没有别的线索。
func (c *Client) DeleteTemplate(ctx context.Context, componentToken string, templateID int64) error {
	q := url.Values{"access_token": {componentToken}}
	body := struct {
		TemplateID string `json:"template_id"`
	}{TemplateID: i64toa(templateID)}
	return c.PostJSON(ctx, pathDeleteTemplate, q, body, nil)
}
