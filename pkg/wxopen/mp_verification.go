package wxopen

import (
	"context"
	"errors"
	"io"
	"net/url"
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
	err := c.mpFilingClient().PostJSON(ctx, "/wxa/sec/queryauth", url.Values{"access_token": {token}}, map[string]string{"taskid": taskID}, &out)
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
