package wxopen

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
)

// 代小程序开发（授权方级，能力清单 §1.4.6–1.4.18）。
//
// [重要] 这一族用的是 **authorizer_access_token**，查询键名 `access_token`。
// 与 wxatemplate.go 那族的区别只在"令牌是谁的"，键名相同 —— 别把两者的令牌传串。
const (
	pathCommit              = "/wxa/commit"
	pathGetQRCode           = "/wxa/get_qrcode"
	pathSubmitAudit         = "/wxa/submit_audit"
	pathUndoCodeAudit       = "/wxa/undocodeaudit"
	pathGetAuditStatus      = "/wxa/get_auditstatus"
	pathGetLatestAudit      = "/wxa/get_latest_auditstatus"
	pathRelease             = "/wxa/release"
	pathRevertCodeRelease   = "/wxa/revertcoderelease"
	pathModifyDomain        = "/wxa/modify_domain"
	pathGetEffectiveDomain  = "/wxa/get_effective_domain"
	pathGetBusinessDomains  = "/wxa/get_effective_webviewdomain"
	pathSetBusinessDomains  = "/wxa/setwebviewdomain"
	pathGetPrivacySetting   = "/cgi-bin/component/getprivacysetting"
	pathSetPrivacySetting   = "/cgi-bin/component/setprivacysetting"
	pathUploadPrivacyFile   = "/cgi-bin/component/uploadprivacyextfile"
	pathGetUserPhoneNumber  = "/wxa/business/getuserphonenumber"
	pathGetUserEncryptKeyed = "/wxa/business/getuserencryptkey"
)

// 审核状态（get_auditstatus / get_latest_auditstatus 的 status 字段）。
//
// [重要] 0 是"成功"不是"未开始"。微信这套码与直觉相反，改动相关判断前先看这里。
const (
	AuditStatusSuccess  = 0 // 审核成功
	AuditStatusRejected = 1 // 审核被拒绝
	AuditStatusPending  = 2 // 审核中
	AuditStatusWithdraw = 3 // 已撤回
	AuditStatusDelayed  = 4 // 审核延后
)

func itoa(n int) string     { return strconv.Itoa(n) }
func i64toa(n int64) string { return strconv.FormatInt(n, 10) }

// CommitInput 是上传代码生成体验版的入参。
type CommitInput struct {
	TemplateID  int64  `json:"template_id"`
	ExtJSON     string `json:"ext_json"`
	UserVersion string `json:"user_version"`
	UserDesc    string `json:"user_desc"`
}

// Commit 用模板库里的模板为该授权方上传代码并生成体验版。
//
// ext_json 是一段**被再次编码成字符串**的 JSON（微信要求如此，不是笔误）。
func (c *Client) Commit(ctx context.Context, token string, in CommitInput) error {
	q := url.Values{"access_token": {token}}
	return c.PostJSON(ctx, pathCommit, q, in, nil)
}

// GetQRCode 取体验版二维码。返回图片二进制与 Content-Type。
//
// path 为空表示二维码指向小程序首页；非空时指向该页面（微信要求已上传过代码）。
func (c *Client) GetQRCode(ctx context.Context, token, path string) ([]byte, string, error) {
	q := url.Values{"access_token": {token}}
	if path != "" {
		q.Set("path", path)
	}
	return c.GetRaw(ctx, pathGetQRCode, q)
}

// SubmitAuditInput 是提交审核的入参。
//
// ItemList 留空是**正常用法**：微信现在按小程序自己配置的服务类目自动处理，
// 只有需要覆盖类目时才传。用 json.RawMessage 透传是刻意的 —— 这个结构微信
// 改过多次，在本层复刻一遍只会成为下一次改版时的负担。
type SubmitAuditInput struct {
	VersionDesc  string `json:"version_desc,omitempty"`
	FeedbackInfo string `json:"feedback_info,omitempty"`
	FeedbackStuf string `json:"feedback_stuff,omitempty"`
	ItemList     any    `json:"item_list,omitempty"`
}

// SubmitAudit 提交审核，返回微信的审核单号。
func (c *Client) SubmitAudit(ctx context.Context, token string, in SubmitAuditInput) (int64, error) {
	q := url.Values{"access_token": {token}}
	var resp struct {
		AuditID int64 `json:"auditid"`
	}
	if err := c.PostJSON(ctx, pathSubmitAudit, q, in, &resp); err != nil {
		return 0, err
	}
	return resp.AuditID, nil
}

// UndoCodeAudit 撤回当前进行中的审核。微信限制每天最多 3 次。
func (c *Client) UndoCodeAudit(ctx context.Context, token string) error {
	q := url.Values{"access_token": {token}}
	return c.GetJSON(ctx, pathUndoCodeAudit, q, nil)
}

// AuditStatus 是审核单的状态。Status 取值见 AuditStatus* 常量。
type AuditStatus struct {
	AuditID int64  `json:"auditid"`
	Status  int    `json:"status"`
	Reason  string `json:"reason"`
	// ScreenShot 是驳回截图的 media_id 列表，微信用 | 分隔。
	ScreenShot      string `json:"screenshot"`
	UserVersion     string `json:"user_version"`
	SubmitAuditTime int64  `json:"submit_audit_time"`
}

// GetAuditStatus 查指定审核单的状态。
func (c *Client) GetAuditStatus(ctx context.Context, token string, auditID int64) (*AuditStatus, error) {
	q := url.Values{"access_token": {token}}
	body := struct {
		AuditID int64 `json:"auditid"`
	}{AuditID: auditID}
	var resp AuditStatus
	if err := c.PostJSON(ctx, pathGetAuditStatus, q, body, &resp); err != nil {
		return nil, err
	}
	// 微信这个接口的响应不回 auditid，补回去省得调用方自己拼。
	resp.AuditID = auditID
	return &resp, nil
}

// GetLatestAuditStatus 查最近一次审核单的状态，供回调、同步及发布前核验。
func (c *Client) GetLatestAuditStatus(ctx context.Context, token string) (*AuditStatus, error) {
	q := url.Values{"access_token": {token}}
	// status=0 表示通过，缺失或 null 时不能使用 int 的零值。
	var resp struct {
		AuditStatus
		ErrCode *int `json:"errcode"`
		Status  *int `json:"status"`
	}
	if err := c.GetJSON(ctx, pathGetLatestAudit, q, &resp); err != nil {
		return nil, err
	}
	if resp.ErrCode == nil || *resp.ErrCode != 0 || resp.Status == nil || resp.AuditID <= 0 {
		return nil, fmt.Errorf("wxopen.GetLatestAuditStatus: 审核结果不完整")
	}
	resp.AuditStatus.Status = *resp.Status
	return &resp.AuditStatus, nil
}

// Release 发布已通过审核的版本。
func (c *Client) Release(ctx context.Context, token string) error {
	q := url.Values{"access_token": {token}}
	var resp struct {
		ErrCode *int `json:"errcode"`
	}
	if err := c.PostJSON(ctx, pathRelease, q, struct{}{}, &resp); err != nil {
		return err
	}
	// 非零 errcode 已由公共客户端转为 APIError。
	if resp.ErrCode == nil || *resp.ErrCode != 0 {
		return fmt.Errorf("wxopen.Release: 微信未明确确认发布成功")
	}
	return nil
}

// HistoryVersion 是可回退到的一个历史版本。
type HistoryVersion struct {
	UserVersion string `json:"user_version"`
	UserDesc    string `json:"user_desc"`
	CommitTime  int64  `json:"commit_time"`
}

// GetHistoryVersions 查可回退的历史版本列表。
func (c *Client) GetHistoryVersions(ctx context.Context, token string) ([]HistoryVersion, error) {
	q := url.Values{"access_token": {token}, "action": {"get_history_version"}}
	var resp struct {
		VersionList []HistoryVersion `json:"version_list"`
	}
	if err := c.GetJSON(ctx, pathRevertCodeRelease, q, &resp); err != nil {
		return nil, err
	}
	return resp.VersionList, nil
}

// RevertCodeRelease 回退线上版本。appVersion 为空表示回退到上一个版本。
func (c *Client) RevertCodeRelease(ctx context.Context, token, appVersion string) error {
	q := url.Values{"access_token": {token}}
	if appVersion != "" {
		q.Set("app_version", appVersion)
	}
	return c.GetJSON(ctx, pathRevertCodeRelease, q, nil)
}

// Domains 是微信的服务器域名。字段使用非 omitempty 的切片：
// modify_domain 的 set 动作要能把某一类**清空**，omitempty 会让空列表消失，
// 微信就会把"清空"读成"不改这一类"。
type Domains struct {
	RequestDomain   []string `json:"requestdomain"`
	WsRequestDomain []string `json:"wsrequestdomain"`
	UploadDomain    []string `json:"uploaddomain"`
	DownloadDomain  []string `json:"downloaddomain"`
	UDPDomain       []string `json:"udpdomain"`
	TCPDomain       []string `json:"tcpdomain"`
}

// ModifyDomain 修改服务器域名。action 取 add / delete / set / get。
// 返回修改后的域名集合（微信在响应里回全量）。
func (c *Client) ModifyDomain(ctx context.Context, token, action string, d Domains) (*Domains, error) {
	q := url.Values{"access_token": {token}}
	var domains *Domains
	if action != "get" {
		for _, list := range []*[]string{
			&d.RequestDomain, &d.WsRequestDomain, &d.UploadDomain, &d.DownloadDomain, &d.UDPDomain, &d.TCPDomain,
		} {
			if *list == nil {
				*list = []string{}
			}
		}
		domains = &d
	}
	body := struct {
		Action string `json:"action"`
		*Domains
	}{Action: action, Domains: domains}
	var resp Domains
	if err := c.PostJSON(ctx, pathModifyDomain, q, body, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetEffectiveDomain 取微信在最近提交或发布后计算的生效域名。
// 响应没有 effective_domain 时返回 nil，和已知的空列表区分。
func (c *Client) GetEffectiveDomain(ctx context.Context, token string) (*Domains, error) {
	q := url.Values{"access_token": {token}}
	var resp struct {
		Effective *Domains `json:"effective_domain"`
	}
	// 微信要求 POST 带上 {}，空请求体会触发 44002。
	if err := c.PostJSON(ctx, pathGetEffectiveDomain, q, struct{}{}, &resp); err != nil {
		return nil, err
	}
	return resp.Effective, nil
}

// BusinessDomainSettings 区分服务商为小程序配置的业务域名与微信实际生效的列表。
type BusinessDomainSettings struct {
	Configured []string `json:"third_webviewdomain"`
	Effective  []string `json:"effective_webviewdomain"`
}

func (c *Client) BusinessDomains(ctx context.Context, token string) (*BusinessDomainSettings, error) {
	var settings BusinessDomainSettings
	if err := c.PostJSON(ctx, pathGetBusinessDomains, url.Values{"access_token": {token}}, struct{}{}, &settings); err != nil {
		return nil, err
	}
	return &settings, nil
}

func (c *Client) ChangeBusinessDomains(ctx context.Context, token, action string, domains []string) error {
	body := map[string]any{"action": action, "webviewdomain": domains}
	return c.PostJSON(ctx, pathSetBusinessDomains, url.Values{"access_token": {token}}, body, &struct{}{})
}

// PrivacyOwnerSetting 是隐私协议里开发者自己的联系方式与设置。
type PrivacyOwnerSetting struct {
	ContactEmail         string `json:"contact_email"`
	ContactPhone         string `json:"contact_phone"`
	ContactQQ            string `json:"contact_qq"`
	ContactWeixin        string `json:"contact_weixin"`
	ExtFileMediaID       string `json:"ext_file_media_id"`
	NoticeMethod         string `json:"notice_method"`
	StoreExpireTimestamp string `json:"store_expire_timestamp,omitempty"`
}

// PrivacySettingItem 是一条隐私类型的说明。
type PrivacySettingItem struct {
	PrivacyKey   string `json:"privacy_key"`
	PrivacyText  string `json:"privacy_text"`
	PrivacyLabel string `json:"privacy_label"`
}

type PrivacyDescription struct {
	Key   string `json:"privacy_key"`
	Label string `json:"privacy_desc"`
}

// PrivacySetting 是 getprivacysetting 的结果。
type PrivacySetting struct {
	// CodeExist 表示小程序是否已上传过代码；为 0 时 privacy_list 必然为空。
	CodeExist    int                  `json:"code_exist"`
	PrivacyList  []string             `json:"privacy_list"`
	SettingList  []PrivacySettingItem `json:"setting_list"`
	UpdateTime   int64                `json:"update_time"`
	OwnerSetting PrivacyOwnerSetting  `json:"owner_setting"`
	Descriptions struct {
		Items []PrivacyDescription `json:"privacy_desc_list"`
	} `json:"privacy_desc"`
	SDKPrivacy json.RawMessage `json:"sdk_privacy_info_list"`
}

const (
	PrivacyOnline      = 1
	PrivacyDevelopment = 2
)

// UploadPrivacyFile 上传隐私指引的 TXT 补充文件，返回微信文件 ID。
func (c *Client) UploadPrivacyFile(ctx context.Context, token, filename string, file io.Reader) (string, error) {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("file", filename)
	if err != nil {
		return "", fmt.Errorf("wxopen.UploadPrivacyFile 创建表单: %w", err)
	}
	if _, err := io.Copy(part, file); err != nil {
		return "", fmt.Errorf("wxopen.UploadPrivacyFile 读取文件: %w", err)
	}
	if err := form.Close(); err != nil {
		return "", fmt.Errorf("wxopen.UploadPrivacyFile 完成表单: %w", err)
	}
	var resp struct {
		MediaID string `json:"ext_file_media_id"`
	}
	q := url.Values{"access_token": {token}}
	if err := c.do(ctx, http.MethodPost, pathUploadPrivacyFile, q, &body, form.FormDataContentType(), &resp); err != nil {
		return "", err
	}
	if resp.MediaID == "" {
		return "", fmt.Errorf("wxopen.UploadPrivacyFile 微信未返回文件 ID")
	}
	return resp.MediaID, nil
}

// GetPrivacySetting 查小程序开发版的隐私协议配置。用授权方令牌。
func (c *Client) GetPrivacySetting(ctx context.Context, token string) (*PrivacySetting, error) {
	return c.GetPrivacySettingForVersion(ctx, token, PrivacyDevelopment)
}

// GetPrivacySettingForVersion 查指定版本的隐私协议配置。用授权方令牌。
func (c *Client) GetPrivacySettingForVersion(ctx context.Context, token string, version int) (*PrivacySetting, error) {
	q := url.Values{"access_token": {token}}
	body := struct {
		PrivacyVer int `json:"privacy_ver"`
	}{PrivacyVer: version}
	var resp PrivacySetting
	if err := c.PostJSON(ctx, pathGetPrivacySetting, q, body, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// SetPrivacySetting 写小程序的隐私协议配置。
//
// [重要] 这是**全量覆盖**：setting_list 传什么就是什么，漏传等于删除。
// 调用方必须先 Get 再改再 Set，不能只带自己关心的那几项。
func (c *Client) SetPrivacySetting(
	ctx context.Context, token string, owner PrivacyOwnerSetting, items []PrivacySettingItem, sdkPrivacy json.RawMessage,
) error {
	q := url.Values{"access_token": {token}}
	body := struct {
		PrivacyVer   int                  `json:"privacy_ver"`
		OwnerSetting PrivacyOwnerSetting  `json:"owner_setting"`
		SettingList  []PrivacySettingItem `json:"setting_list"`
		SDKPrivacy   json.RawMessage      `json:"sdk_privacy_info_list,omitempty"`
	}{PrivacyVer: PrivacyDevelopment, OwnerSetting: owner, SettingList: items, SDKPrivacy: sdkPrivacy}
	return c.PostJSON(ctx, pathSetPrivacySetting, q, body, nil)
}

// PhoneInfo 是 getuserphonenumber 的结果。
//
// [边界] 本服务只做通道：把它原样交给下游业务服务，不落库、不建用户。
type PhoneInfo struct {
	PhoneNumber     string `json:"phoneNumber"`
	PurePhoneNumber string `json:"purePhoneNumber"`
	CountryCode     string `json:"countryCode"`
	Watermark       struct {
		Timestamp int64  `json:"timestamp"`
		AppID     string `json:"appid"`
	} `json:"watermark"`
}

// GetUserPhoneNumber 用小程序前端拿到的 code 换手机号。
func (c *Client) GetUserPhoneNumber(ctx context.Context, token, code string) (*PhoneInfo, error) {
	q := url.Values{"access_token": {token}}
	body := struct {
		Code string `json:"code"`
	}{Code: code}
	var resp struct {
		PhoneInfo PhoneInfo `json:"phone_info"`
	}
	if err := c.PostJSON(ctx, pathGetUserPhoneNumber, q, body, &resp); err != nil {
		return nil, err
	}
	return &resp.PhoneInfo, nil
}

// UserEncryptKey 是用户的一份加密密钥。
type UserEncryptKey struct {
	EncryptKey string `json:"encrypt_key"`
	Version    int    `json:"version"`
	ExpireIn   int    `json:"expire_in"`
	IV         string `json:"iv"`
}

// GetUserEncryptKey 取用户的加密密钥列表。
//
// [注] 与本包其它 POST 不同：参数全部在 query 上，请求体为空。
// signature 由调用方按 hmac_sha256(session_key, "") 算好传入。
func (c *Client) GetUserEncryptKey(
	ctx context.Context, token, openID, signature, sigMethod string,
) ([]UserEncryptKey, error) {
	q := url.Values{
		"access_token": {token},
		"openid":       {openID},
		"signature":    {signature},
		"sig_method":   {sigMethod},
	}
	var resp struct {
		KeyInfoList []UserEncryptKey `json:"key_info_list"`
	}
	if err := c.PostJSON(ctx, pathGetUserEncryptKeyed, q, nil, &resp); err != nil {
		return nil, err
	}
	return resp.KeyInfoList, nil
}
