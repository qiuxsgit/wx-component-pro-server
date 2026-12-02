package wxopen

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
)

// 授权链路的接口路径。
const (
	pathCreatePreAuthCode = "/cgi-bin/component/api_create_preauthcode"
	pathQueryAuth         = "/cgi-bin/component/api_query_auth"
	pathGetAuthorizerInfo = "/cgi-bin/component/api_get_authorizer_info"
	pathGetAuthorizerList = "/cgi-bin/component/api_get_authorizer_list"
)

// AuthResult 是 api_query_auth 的解析结果。
type AuthResult struct {
	AuthorizerAppID string
	AccessToken     string
	RefreshToken    string
	ExpiresIn       int
	FuncIDs         []int
}

// AuthorizerInfo 是 api_get_authorizer_info 的解析结果。
// Raw 保留 authorizer_info 子对象的原文快照：微信这个响应字段多且会加，快照让我们无需改 DDL 就能保住新字段。
// 快照不含响应信封里平级的 authorization_info，因此 authorizer_appid 不在其中（需从 QueryAuth 结果取）。
//
// FuncIDs 来自平级的 authorization_info.func_info —— 它**不在** Raw 快照里，是单独解出来的。
// 这条接口与 QueryAuth 是取权限集的两个来源，区别在于：QueryAuth 要 auth_code（只有刚授权时才有），
// 本接口只要 appid，所以缺权限集的授权方只能从这里补。
type AuthorizerInfo struct {
	NickName      string
	HeadImg       string
	UserName      string
	Alias         string
	PrincipalName string
	ServiceType   int8
	VerifyType    int8
	AccountType   int8
	FuncIDs       []int
	Raw           []byte
}

// idWrapper 对应微信大量使用的 {"id": N} 嵌套形态。
type idWrapper struct {
	ID int `json:"id"`
}

// funcInfoItem 对应 func_info 的三层嵌套 [{"funcscope_category":{"id":N}}]。
type funcInfoItem struct {
	FuncscopeCategory idWrapper `json:"funcscope_category"`
}

type authorizationInfo struct {
	AuthorizerAppID string         `json:"authorizer_appid"`
	AccessToken     string         `json:"authorizer_access_token"`
	RefreshToken    string         `json:"authorizer_refresh_token"`
	ExpiresIn       int            `json:"expires_in"`
	FuncInfo        []funcInfoItem `json:"func_info"`
}

type createPreAuthCodeReq struct {
	ComponentAppID string `json:"component_appid"`
}

type createPreAuthCodeResp struct {
	PreAuthCode string `json:"pre_auth_code"`
	ExpiresIn   int    `json:"expires_in"`
}

// CreatePreAuthCode 取预授权码，用于拼授权页链接。预授权码有效期约 10 分钟。
func (c *Client) CreatePreAuthCode(ctx context.Context, componentToken, componentAppID string) (string, int, error) {
	q := url.Values{"component_access_token": {componentToken}}
	req := createPreAuthCodeReq{ComponentAppID: componentAppID}

	var resp createPreAuthCodeResp
	if err := c.PostJSON(ctx, pathCreatePreAuthCode, q, req, &resp); err != nil {
		return "", 0, err
	}
	return resp.PreAuthCode, resp.ExpiresIn, nil
}

type queryAuthReq struct {
	ComponentAppID    string `json:"component_appid"`
	AuthorizationCode string `json:"authorization_code"`
}

type queryAuthResp struct {
	AuthorizationInfo authorizationInfo `json:"authorization_info"`
}

// QueryAuth 用授权码换授权信息。**这是唯一能拿到 refresh_token 的入口之一**
// （另一个是授权推送事件），微信不提供查询接口——拿到必须落库。
func (c *Client) QueryAuth(ctx context.Context, componentToken, componentAppID, authCode string) (*AuthResult, error) {
	q := url.Values{"component_access_token": {componentToken}}
	req := queryAuthReq{
		ComponentAppID:    componentAppID,
		AuthorizationCode: authCode,
	}

	var resp queryAuthResp
	if err := c.PostJSON(ctx, pathQueryAuth, q, req, &resp); err != nil {
		return nil, err
	}

	info := resp.AuthorizationInfo
	out := &AuthResult{
		AuthorizerAppID: info.AuthorizerAppID,
		AccessToken:     info.AccessToken,
		RefreshToken:    info.RefreshToken,
		ExpiresIn:       info.ExpiresIn,
	}
	for _, f := range info.FuncInfo {
		out.FuncIDs = append(out.FuncIDs, f.FuncscopeCategory.ID)
	}
	return out, nil
}

type getAuthorizerInfoReq struct {
	ComponentAppID  string `json:"component_appid"`
	AuthorizerAppID string `json:"authorizer_appid"`
}

// GetAuthorizerInfo 拉授权方账号详情，并保留 authorizer_info 子对象的原文快照。
// 快照范围仅限 authorizer_info，不含平级的 authorization_info，故 authorizer_appid 不在其中。
func (c *Client) GetAuthorizerInfo(ctx context.Context, componentToken, componentAppID, authorizerAppID string) (*AuthorizerInfo, error) {
	q := url.Values{"component_access_token": {componentToken}}
	req := getAuthorizerInfoReq{
		ComponentAppID:  componentAppID,
		AuthorizerAppID: authorizerAppID,
	}

	// 先只切出 authorizer_info 这一段原始 JSON，再二次解析已知字段：
	// Raw 快照要保留的是「微信将来给这个账号加的字段」，而不是整个响应信封——
	// 信封里平级的 authorization_info 不属于 AuthorizerInfo 的数据，不该混进快照。
	//
	// authorization_info 仍要解：权限集在它的 func_info 里，而那是本接口**独有**的价值——
	// 授权完成后就没有 auth_code 了，走不了 QueryAuth，权限集只能从这条路补回来。
	var resp struct {
		AuthorizerInfo    json.RawMessage   `json:"authorizer_info"`
		AuthorizationInfo authorizationInfo `json:"authorization_info"`
	}
	if err := c.PostJSON(ctx, pathGetAuthorizerInfo, q, req, &resp); err != nil {
		return nil, err
	}

	var ai struct {
		NickName        string    `json:"nick_name"`
		HeadImg         string    `json:"head_img"`
		UserName        string    `json:"user_name"`
		Alias           string    `json:"alias"`
		PrincipalName   string    `json:"principal_name"`
		ServiceTypeInfo idWrapper `json:"service_type_info"`
		VerifyTypeInfo  idWrapper `json:"verify_type_info"`
		MiniProgramInfo any       `json:"MiniProgramInfo"`
	}
	if err := json.Unmarshal(resp.AuthorizerInfo, &ai); err != nil {
		return nil, fmt.Errorf("wxopen.GetAuthorizerInfo 解析: %w", err)
	}

	out := &AuthorizerInfo{
		NickName:      ai.NickName,
		HeadImg:       ai.HeadImg,
		UserName:      ai.UserName,
		Alias:         ai.Alias,
		PrincipalName: ai.PrincipalName,
		ServiceType:   int8(ai.ServiceTypeInfo.ID),
		VerifyType:    int8(ai.VerifyTypeInfo.ID),
		Raw:           resp.AuthorizerInfo,
	}
	// 有 MiniProgramInfo 即小程序，否则按公众号。
	if ai.MiniProgramInfo != nil {
		out.AccountType = 2
	} else {
		out.AccountType = 1
	}
	for _, f := range resp.AuthorizationInfo.FuncInfo {
		out.FuncIDs = append(out.FuncIDs, f.FuncscopeCategory.ID)
	}
	return out, nil
}

type getAuthorizerListReq struct {
	ComponentAppID string `json:"component_appid"`
	Offset         int    `json:"offset"`
	Count          int    `json:"count"`
}

type getAuthorizerListResp struct {
	TotalCount int `json:"total_count"`
	List       []struct {
		AuthorizerAppID string `json:"authorizer_appid"`
	} `json:"list"`
}

// GetAuthorizerList 拉已授权账号列表，用于对账。
//
// [重要] 这个接口**只返回 appid 列表，不返回 refresh_token**——
// 所以它能发现「本地缺了哪个授权方」，但补不回凭据，缺的只能让商户重新授权。
func (c *Client) GetAuthorizerList(ctx context.Context, componentToken, componentAppID string, offset, count int) ([]string, int, error) {
	q := url.Values{"component_access_token": {componentToken}}
	req := getAuthorizerListReq{
		ComponentAppID: componentAppID,
		Offset:         offset,
		Count:          count,
	}

	var resp getAuthorizerListResp
	if err := c.PostJSON(ctx, pathGetAuthorizerList, q, req, &resp); err != nil {
		return nil, 0, err
	}

	appIDs := make([]string, 0, len(resp.List))
	for _, it := range resp.List {
		appIDs = append(appIDs, it.AuthorizerAppID)
	}
	return appIDs, resp.TotalCount, nil
}
