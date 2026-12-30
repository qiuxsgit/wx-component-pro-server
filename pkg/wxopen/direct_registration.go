package wxopen

import (
	"context"
	"errors"
	"net/http"
	"net/url"
)

// RegistrationRequest is a server-side request. Only the fields of the chosen action are sent.
type RegistrationRequest struct {
	Personal, Query                                  bool
	Name, Code, LegalPersonaName, LegalPersonaWechat string
	CodeType                                         int
	WXUser, TaskID, Phone                            string
}

type RegistrationResponse struct {
	TaskID       string `json:"taskid"`
	AuthorizeURL string `json:"authorize_url"`
	Status       *int   `json:"status"`
	ErrCode      *int   `json:"errcode"`
}

func (c *Client) RegisterMiniProgram(ctx context.Context, token string, r RegistrationRequest) (RegistrationResponse, error) {
	path, action := "/cgi-bin/component/fastregisterweapp", "create"
	body := map[string]any{}
	if r.Personal {
		path = "/wxa/component/fastregisterpersonalweapp"
		body["new_version"] = true
		if r.Query {
			action = "query"
			body["taskid"] = r.TaskID
		} else {
			body["wxuser"] = r.WXUser
		}
	} else {
		body["name"], body["legal_persona_name"], body["legal_persona_wechat"] = r.Name, r.LegalPersonaName, r.LegalPersonaWechat
		if r.Query {
			action = "search"
		} else {
			body["code"], body["code_type"] = r.Code, r.CodeType
		}
	}
	if !r.Query && r.Phone != "" {
		body["component_phone"] = r.Phone
	}
	hc := *c.hc
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client := Client{baseURL: c.baseURL, hc: &hc}
	var out RegistrationResponse
	err := client.PostJSON(ctx, path, url.Values{"component_access_token": {token}, "action": {action}}, body, &out)
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) {
			return RegistrationResponse{}, &APIError{ErrCode: apiErr.ErrCode}
		}
		return RegistrationResponse{}, errors.New("微信注册请求结果不明")
	}
	if out.ErrCode == nil && out.TaskID == "" && out.Status == nil {
		return RegistrationResponse{}, errors.New("未收到微信注册结果")
	}
	return out, nil
}
