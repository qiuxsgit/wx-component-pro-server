package wxopen

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
)

// 禁止重定向重复提交申请、转发证件或在 Referer 中暴露令牌。
func (c *Client) mpFilingClient() *Client {
	hc := *c.hc
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{baseURL: c.baseURL, hc: &hc}
}

func (c *Client) ApplyFiling(ctx context.Context, token string, data FilingData) (FilingResult, error) {
	var out FilingResult
	err := c.mpFilingClient().PostJSON(ctx, "/wxa/icp/apply_icp_filing", url.Values{"access_token": {token}}, data, &out)
	if err == nil && out.ErrCode == nil {
		err = errors.New("微信未返回备案申请结果")
	}
	return out, err
}

func (c *Client) SubmitAuthAndICP(ctx context.Context, token string, data CombinedData) (CombinedResult, error) {
	var out CombinedResult
	data.AuthData.PayType = 2
	if data.AuthData.TaskID == "" {
		data.AuthData.ContactInfo.Mobile = ""
	}
	err := c.mpFilingClient().PostJSON(ctx, "/wxa/sec/submit_auth_and_icp", url.Values{"access_token": {token}}, data, &out)
	if err == nil && out.ProcedureID == "" {
		err = errors.New("微信未返回认证备案流程号")
	}
	return out, err
}

func (c *Client) QueryAuthAndICP(ctx context.Context, token, procedureID string) (CombinedResult, error) {
	var out CombinedResult
	err := c.mpFilingClient().PostJSON(ctx, "/wxa/sec/query_auth_and_icp", url.Values{"access_token": {token}}, map[string]string{"procedure_id": procedureID}, &out)
	return out, err
}

func (c *Client) CreateICPVerifyTask(ctx context.Context, token string, alongWithAuth bool) (FilingVerifyTask, error) {
	var out FilingVerifyTask
	err := c.mpFilingClient().PostJSON(ctx, "/wxa/icp/create_icp_verifytask", url.Values{"access_token": {token}}, map[string]bool{"along_with_auth": alongWithAuth}, &out)
	if err == nil && out.TaskID == "" {
		err = errors.New("微信未返回核身任务号")
	}
	return out, err
}

func (c *Client) QueryICPVerifyTask(ctx context.Context, token, taskID string) (FilingVerifyTask, error) {
	var out FilingVerifyTask
	err := c.mpFilingClient().PostJSON(ctx, "/wxa/icp/query_icp_verifytask", url.Values{"access_token": {token}}, map[string]string{"task_id": taskID}, &out)
	return out, err
}

func (c *Client) GetICPEntranceInfo(ctx context.Context, token string) (FilingEntrance, error) {
	var out struct {
		Info FilingEntrance `json:"info"`
	}
	err := c.mpFilingClient().GetJSON(ctx, "/wxa/icp/get_icp_entrance_info", url.Values{"access_token": {token}}, &out)
	return out.Info, err
}

func (c *Client) GetOnlineICPOrder(ctx context.Context, token string) (OnlineFilingOrder, error) {
	var out OnlineFilingOrder
	err := c.mpFilingClient().GetJSON(ctx, "/wxa/icp/get_online_icp_order", url.Values{"access_token": {token}}, &out)
	return out, err
}

// 微信字段表为数组，官方个人和企业回包示例均为单个对象。
type FiledApplets []FilingApplet

func (a *FiledApplets) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '{' {
		var item FilingApplet
		if err := json.Unmarshal(data, &item); err != nil {
			return err
		}
		*a = []FilingApplet{item}
		return nil
	}
	return json.Unmarshal(data, (*[]FilingApplet)(a))
}

func (c *Client) ICPDistricts(ctx context.Context, token string) ([]FilingDistrict, error) {
	var out struct {
		Items []FilingDistrict `json:"items"`
	}
	err := c.mpFilingClient().GetJSON(ctx, "/wxa/icp/query_icp_district_code", url.Values{"access_token": {token}}, &out)
	return out.Items, err
}

func (c *Client) icpOptions(ctx context.Context, token, path string) ([]FilingOption, error) {
	var out struct {
		Items []FilingOption `json:"items"`
	}
	err := c.mpFilingClient().GetJSON(ctx, path, url.Values{"access_token": {token}}, &out)
	return out.Items, err
}

func (c *Client) ICPCertificateTypes(ctx context.Context, token string) ([]FilingOption, error) {
	return c.icpOptions(ctx, token, "/wxa/icp/query_icp_certificate_types")
}
func (c *Client) ICPSubjectTypes(ctx context.Context, token string) ([]FilingOption, error) {
	return c.icpOptions(ctx, token, "/wxa/icp/query_icp_subject_types")
}
func (c *Client) ICPApprovalTypes(ctx context.Context, token string) ([]FilingOption, error) {
	return c.icpOptions(ctx, token, "/wxa/icp/query_icp_nrlx_types")
}
func (c *Client) ICPServiceContentTypes(ctx context.Context, token string) ([]FilingOption, error) {
	return c.icpOptions(ctx, token, "/wxa/icp/query_icp_service_content_types")
}

type FilingMedia struct {
	Type            string
	OrderField      string
	CertificateType *int
}

func (c *Client) UploadICPMedia(ctx context.Context, token, name string, media FilingMedia, file io.Reader) (string, error) {
	if (media.Type != "image" && media.Type != "video") || media.OrderField == "" {
		return "", errors.New("备案材料缺少有效的类型或字段")
	}
	fields := map[string]string{"type": media.Type, "icp_order_field": media.OrderField}
	if media.CertificateType != nil {
		fields["certificate_type"] = strconv.Itoa(*media.CertificateType)
	}
	var out struct {
		ID string `json:"media_id"`
	}
	err := c.uploadMPMaterial(ctx, "/wxa/icp/upload_icp_media", token, name, fields, file, &out)
	if err == nil && out.ID == "" {
		err = errors.New("微信未返回备案材料标识")
	}
	return out.ID, err
}

func (c *Client) uploadMPMaterial(ctx context.Context, path, token, name string, fields map[string]string, file io.Reader, out any) error {
	var envelope bytes.Buffer
	w := multipart.NewWriter(&envelope)
	for k, v := range fields {
		if err := w.WriteField(k, v); err != nil {
			return err
		}
	}
	if _, err := w.CreateFormFile("media", name); err != nil {
		return err
	}
	boundary := envelope.Len()
	if err := w.Close(); err != nil {
		return err
	}
	// 视频直接传输，仅在内存中构造 multipart 首尾。
	data := envelope.Bytes()
	body := io.MultiReader(bytes.NewReader(data[:boundary]), file, bytes.NewReader(data[boundary:]))
	return c.mpFilingClient().do(ctx, http.MethodPost, path, url.Values{"access_token": {token}}, body, w.FormDataContentType(), out)
}
