package wxopen

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"reflect"
)

func (c *Client) VerifyMiniProgram(ctx context.Context, token string, data AuthData, refill bool) (VerificationResult, error) {
	path := "/wxa/sec/wxaauth"
	if refill {
		if data.TaskID == "" {
			return VerificationResult{}, errors.New("微信认证重填缺少原任务号")
		}
		path = "/wxa/sec/reauth"
	} else {
		data.TaskID = ""
		data.ContactInfo.Mobile = ""
	}
	data.PayType = 2
	var out VerificationResult
	err := c.mpFilingClient().PostJSON(ctx, path, url.Values{"access_token": {token}}, struct {
		AuthData AuthData `json:"auth_data"`
	}{data}, &out)
	if err == nil && out.TaskID == "" {
		err = errors.New("微信未返回认证任务号")
	}
	return out, err
}

func (c *Client) QueryMiniProgramAuth(ctx context.Context, token, taskID string) (VerificationResult, error) {
	var out VerificationResult
	// 订单号可以是整数或带引号的整数，避免经由浮点数丢失精度。
	wire := struct {
		*VerificationResult
		OrderID json.Number `json:"orderid"`
	}{VerificationResult: &out}
	err := c.mpFilingClient().PostJSON(ctx, "/wxa/sec/queryauth", url.Values{"access_token": {token}}, map[string]string{"taskid": taskID}, &wire)
	if err == nil && wire.OrderID != "" {
		id, parseErr := wire.OrderID.Int64()
		if parseErr != nil {
			return VerificationResult{}, &json.UnmarshalTypeError{Field: "orderid", Value: "number", Type: reflect.TypeFor[int64]()}
		}
		out.OrderID = &id
	}
	return out, err
}

func (c *Client) AuthIdentityTree(ctx context.Context, token string) ([]AuthIdentity, error) {
	var out struct {
		Items []AuthIdentity `json:"identity_tree_list"`
	}
	err := c.mpFilingClient().GetJSON(ctx, "/wxa/sec/authidentitytree", url.Values{"access_token": {token}}, &out)
	return out.Items, err
}

func (c *Client) UploadAuthMaterial(ctx context.Context, token, name string, file io.Reader) (string, error) {
	var out struct {
		ID string `json:"mediaid"`
	}
	err := c.uploadMPMaterial(ctx, "/wxa/sec/uploadauthmaterial", token, name, nil, file, &out)
	if err == nil && out.ID == "" {
		err = errors.New("微信未返回认证材料标识")
	}
	return out.ID, err
}

// GetMPReleaseTime 只看微信线上版，不把体验版或缺失字段当作已发布。
func (c *Client) GetMPReleaseTime(ctx context.Context, token string) (int64, error) {
	var out struct {
		Release struct {
			Time *int64 `json:"release_time"`
		} `json:"release_info"`
	}
	if err := c.mpFilingClient().PostJSON(ctx, "/wxa/getversioninfo", url.Values{"access_token": {token}}, struct{}{}, &out); err != nil {
		return 0, err
	}
	if out.Release.Time == nil || *out.Release.Time < 0 {
		return 0, errors.New("微信未返回有效的线上发布时间")
	}
	return *out.Release.Time, nil
}
