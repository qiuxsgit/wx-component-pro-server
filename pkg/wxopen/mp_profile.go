package wxopen

import (
	"context"
	"errors"
	"net/url"
	"strconv"
)

// MPQuota 指针区分未下发和额度为零。
type MPQuota struct {
	Used  *int `json:"modify_used_count,omitempty"`
	Limit *int `json:"modify_quota,omitempty"`
}

type MPNameCheck struct {
	Hit     *bool  `json:"hit_condition"`
	Wording string `json:"wording"`
}

func (c *Client) CheckMPName(ctx context.Context, token, name string) (*MPNameCheck, error) {
	var out MPNameCheck
	err := c.PostJSON(ctx, "/cgi-bin/wxverify/checkwxverifynickname", url.Values{"access_token": {token}}, map[string]string{"nick_name": name}, &out)
	if err == nil && out.Hit == nil {
		return nil, errors.New("微信未返回名称检测结果")
	}
	return &out, err
}

type MPBasicInfo struct {
	AppID          string `json:"appid"`
	Nickname       string `json:"nickname"`
	PrincipalName  string `json:"principal_name"`
	PrincipalType  *int   `json:"principal_type,omitempty"`
	RealnameStatus *int   `json:"realname_status,omitempty"`
	Verify         *struct {
		Qualification *bool `json:"qualification_verify,omitempty"`
		Naming        *bool `json:"naming_verify,omitempty"`
		Annual        *bool `json:"annual_review,omitempty"`
		Begin         int64 `json:"annual_review_begin_time,omitempty"`
		End           int64 `json:"annual_review_end_time,omitempty"`
	} `json:"wx_verify_info,omitempty"`
	Name *struct {
		MPQuota
		Nickname string `json:"nickname"`
	} `json:"nickname_info,omitempty"`
	Signature *struct {
		MPQuota
		Signature string `json:"signature"`
	} `json:"signature_info,omitempty"`
	Head *struct {
		MPQuota
		URL string `json:"head_image_url"`
	} `json:"head_image_info,omitempty"`
}

func (c *Client) MPBasicInfo(ctx context.Context, token string) (*MPBasicInfo, error) {
	var out MPBasicInfo
	// 按微信请求示例，查询无请求体。
	if err := c.GetJSON(ctx, "/cgi-bin/account/getaccountbasicinfo", url.Values{"access_token": {token}}, &out); err != nil {
		return nil, err
	}
	if out.Name != nil && out.Name.Nickname != "" {
		out.Nickname = out.Name.Nickname
	}
	return &out, nil
}

func (c *Client) MPSearchable(ctx context.Context, token string) (bool, error) {
	var out struct {
		Status *int `json:"status"`
	}
	if err := c.GetJSON(ctx, "/wxa/getwxasearchstatus", url.Values{"access_token": {token}}, &out); err != nil {
		return false, err
	}
	if out.Status == nil || (*out.Status != 0 && *out.Status != 1) {
		return false, errors.New("微信未返回有效的搜索状态")
	}
	return *out.Status == 0, nil
}

func (c *Client) SetMPSearchable(ctx context.Context, token string, searchable bool) error {
	status := 1
	if searchable {
		status = 0
	}
	return c.writeMPProfile(ctx, token, "/wxa/changewxasearchstatus", map[string]int{"status": status})
}

func (c *Client) SetMPSignature(ctx context.Context, token, signature string) error {
	return c.writeMPProfile(ctx, token, "/cgi-bin/account/modifysignature", map[string]string{"signature": signature})
}

type MPNameResult struct {
	AuditID int64  `json:"audit_id"`
	Wording string `json:"wording"`
}
type MPNameAudit struct {
	Nickname string `json:"nickname"`
	Status   int    `json:"audit_stat"`
	Reason   string `json:"fail_reason,omitempty"`
}

func (c *Client) SetMPName(ctx context.Context, token, name, proof string, media []string) (*MPNameResult, error) {
	body := map[string]string{"nick_name": name, proof: media[0]}
	for i, item := range media[1:] {
		body["naming_other_stuff_"+strconv.Itoa(i+1)] = item
	}
	var out struct {
		MPNameResult
		Code *int `json:"errcode"`
	}
	if err := c.PostJSON(ctx, "/wxa/setnickname", url.Values{"access_token": {token}}, body, &out); err != nil {
		return nil, err
	}
	if out.Code == nil && out.AuditID == 0 {
		return nil, ErrProfileReceipt
	}
	return &out.MPNameResult, nil
}

func (c *Client) MPNameStatus(ctx context.Context, token string, id int64) (*MPNameAudit, error) {
	var out MPNameAudit
	if err := c.PostJSON(ctx, "/wxa/api_wxa_querynickname", url.Values{"access_token": {token}}, map[string]int64{"audit_id": id}, &out); err != nil {
		return nil, err
	}
	if out.Status < 1 || out.Status > 3 {
		return nil, errors.New("微信未返回有效的名称审核状态")
	}
	return &out, nil
}

func (c *Client) SetMPAvatar(ctx context.Context, token, media string) error {
	body := map[string]string{"head_img_media_id": media, "x1": "0", "y1": "0", "x2": "1", "y2": "1"}
	return c.writeMPProfile(ctx, token, "/cgi-bin/account/modifyheadimage", body)
}

var ErrProfileReceipt = errors.New("微信未确认修改结果，请先刷新资料核对，勿重复提交")

func (c *Client) writeMPProfile(ctx context.Context, token, path string, body any) error {
	var out struct {
		Code *int `json:"errcode"`
	}
	if err := c.PostJSON(ctx, path, url.Values{"access_token": {token}}, body, &out); err != nil {
		return err
	}
	if out.Code == nil {
		return ErrProfileReceipt
	}
	return nil
}
