package wxopen_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

// capture 记录一次请求的路径、query 与请求体，供断言协议细节用。
type capture struct {
	method string
	path   string
	query  map[string][]string
	body   map[string]any
}

func serve(t *testing.T, resp string, got *capture) *wxopen.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.method = r.Method
		got.path = r.URL.Path
		got.query = r.URL.Query()
		raw, _ := io.ReadAll(r.Body)
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &got.body)
		}
		_, _ = w.Write([]byte(resp))
	}))
	t.Cleanup(srv.Close)
	return wxopen.NewClient(wxopen.WithBaseURL(srv.URL))
}

// [重要] 模板库那族用 component_access_token，但查询键名是 access_token。
// 键名传错的表现是 41001/40001，很容易被误判成令牌过期。
func TestTemplateAPIsUseAccessTokenQueryKey(t *testing.T) {
	var got capture
	c := serve(t, `{"errcode":0,"template_list":[{"template_id":7,"user_version":"1.0"}]}`, &got)

	list, err := c.GetTemplateList(context.Background(), "comp-token", 0)
	if err != nil {
		t.Fatalf("GetTemplateList() error = %v", err)
	}
	if got.path != "/wxa/gettemplatelist" {
		t.Errorf("path = %s", got.path)
	}
	if got.query["access_token"][0] != "comp-token" {
		t.Errorf("query = %v，凭据必须挂在 access_token 键上", got.query)
	}
	if len(list) != 1 || list[0].TemplateID != 7 {
		t.Errorf("list = %+v", list)
	}
}

// template_id 必须以字符串发送 —— 微信文档给的就是字符串形态。
func TestDeleteTemplateSendsStringID(t *testing.T) {
	var got capture
	c := serve(t, `{"errcode":0}`, &got)

	if err := c.DeleteTemplate(context.Background(), "comp-token", 12345); err != nil {
		t.Fatalf("DeleteTemplate() error = %v", err)
	}
	if _, ok := got.body["template_id"].(string); !ok {
		t.Fatalf("template_id 类型 = %T，want string", got.body["template_id"])
	}
	if got.body["template_id"] != "12345" {
		t.Errorf("template_id = %v", got.body["template_id"])
	}
}

func TestCommitSendsFourFields(t *testing.T) {
	var got capture
	c := serve(t, `{"errcode":0}`, &got)

	err := c.Commit(context.Background(), "auth-token", wxopen.CommitInput{
		TemplateID: 0, ExtJSON: `{"extAppid":"wx1"}`, UserVersion: "1.2.0", UserDesc: "改了首页",
	})
	if err != nil {
		t.Fatalf("Commit() error = %v", err)
	}
	if got.path != "/wxa/commit" || got.query["access_token"][0] != "auth-token" {
		t.Errorf("path=%s query=%v", got.path, got.query)
	}
	// ext_json 是"被再次编码成字符串的 JSON"，不能是对象。
	if _, ok := got.body["ext_json"].(string); !ok {
		t.Errorf("ext_json 类型 = %T，want string", got.body["ext_json"])
	}
	if got.body["template_id"] != float64(0) || got.body["user_version"] != "1.2.0" || got.body["user_desc"] != "改了首页" {
		t.Errorf("body = %v", got.body)
	}
}

func TestSubmitAuditReturnsAuditID(t *testing.T) {
	var got capture
	c := serve(t, `{"errcode":0,"auditid":98765432}`, &got)

	id, err := c.SubmitAudit(context.Background(), "auth-token",
		wxopen.SubmitAuditInput{VersionDesc: "首次提审"})
	if err != nil {
		t.Fatalf("SubmitAudit() error = %v", err)
	}
	if id != 98765432 {
		t.Errorf("auditID = %d", id)
	}
	// item_list 留空是正常用法，不能变成 "item_list": null 之类的显式空值。
	if _, present := got.body["item_list"]; present {
		t.Errorf("item_list 不该出现在请求体里：%v", got.body)
	}
}

// get_auditstatus 的响应不带 auditid，本层补回去，否则调用方要自己记。
func TestGetAuditStatusFillsAuditID(t *testing.T) {
	var got capture
	c := serve(t, `{"errcode":0,"status":1,"reason":"类目不符","screenshot":"m1|m2"}`, &got)

	st, err := c.GetAuditStatus(context.Background(), "auth-token", 4242)
	if err != nil {
		t.Fatalf("GetAuditStatus() error = %v", err)
	}
	if st.AuditID != 4242 {
		t.Errorf("AuditID = %d, want 4242（响应里没有，须由本层补）", st.AuditID)
	}
	if st.Status != wxopen.AuditStatusRejected || st.Reason != "类目不符" {
		t.Errorf("status = %+v", st)
	}
}

func TestGetHistoryVersionsUsesActionQuery(t *testing.T) {
	var got capture
	c := serve(t, `{"errcode":0,"version_list":[{"user_version":"1.1","commit_time":100}]}`, &got)

	vs, err := c.GetHistoryVersions(context.Background(), "auth-token")
	if err != nil {
		t.Fatalf("GetHistoryVersions() error = %v", err)
	}
	if got.query["action"][0] != "get_history_version" {
		t.Errorf("query = %v，缺 action 会变成「执行回退」", got.query)
	}
	if len(vs) != 1 || vs[0].UserVersion != "1.1" {
		t.Errorf("versions = %+v", vs)
	}
}

// set 动作要能把某一类域名清空，所以四个字段都不能 omitempty。
func TestModifyDomainKeepsEmptyLists(t *testing.T) {
	var got capture
	c := serve(t, `{"errcode":0,"requestdomain":["https://a.com"]}`, &got)

	_, err := c.ModifyDomain(context.Background(), "auth-token", "set", wxopen.Domains{
		RequestDomain: []string{"https://a.com"},
	})
	if err != nil {
		t.Fatalf("ModifyDomain() error = %v", err)
	}
	if got.body["action"] != "set" {
		t.Errorf("action = %v", got.body["action"])
	}
	for _, key := range []string{"requestdomain", "wsrequestdomain", "uploaddomain", "downloaddomain"} {
		if _, present := got.body[key]; !present {
			t.Errorf("%s 缺失 —— set 动作下缺字段会被微信读成「这一类不改」", key)
		}
	}
}

func TestModifyDomainSendsArraysForUnspecifiedTypes(t *testing.T) {
	for _, action := range []string{"add", "delete"} {
		var got capture
		c := serve(t, `{"errcode":0}`, &got)
		if _, err := c.ModifyDomain(context.Background(), "auth-token", action, wxopen.Domains{
			RequestDomain: []string{"https://example.com"},
		}); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"wsrequestdomain", "uploaddomain", "downloaddomain", "udpdomain", "tcpdomain"} {
			if values, ok := got.body[key].([]any); !ok || len(values) != 0 {
				t.Errorf("%s %s = %#v, want []", action, key, got.body[key])
			}
		}
	}
}

func TestGetEffectiveDomainDecodesPublishedGroup(t *testing.T) {
	var got capture
	c := serve(t, `{"third_domain":{"requestdomain":["https://configured.example"]},"effective_domain":{"requestdomain":["https://live.example"]}}`, &got)
	domains, err := c.GetEffectiveDomain(context.Background(), "auth-token")
	if err != nil || domains == nil || len(domains.RequestDomain) != 1 || domains.RequestDomain[0] != "https://live.example" {
		t.Fatalf("GetEffectiveDomain = %+v, %v", domains, err)
	}
	if got.path != "/wxa/get_effective_domain" {
		t.Fatalf("path = %s", got.path)
	}
	if got.body == nil || len(got.body) != 0 {
		t.Errorf("request body = %#v, want {}", got.body)
	}
}

func TestGetEffectiveDomainDistinguishesMissingGroup(t *testing.T) {
	for _, tc := range []struct {
		response string
		missing  bool
	}{
		{`{"third_domain":{}}`, true},
		{`{"effective_domain":{}}`, false},
	} {
		c := serve(t, tc.response, &capture{})
		domains, err := c.GetEffectiveDomain(context.Background(), "auth-token")
		if err != nil || (domains == nil) != tc.missing {
			t.Errorf("GetEffectiveDomain(%s) = %+v, %v", tc.response, domains, err)
		}
	}
}

func TestBusinessDomains(t *testing.T) {
	var got capture
	c := serve(t, `{"third_webviewdomain":["https://a.com"],"effective_webviewdomain":["https://b.com"]}`, &got)
	settings, err := c.BusinessDomains(t.Context(), "authorizer")
	if err != nil || settings == nil || len(settings.Configured) != 1 || settings.Configured[0] != "https://a.com" ||
		len(settings.Effective) != 1 || settings.Effective[0] != "https://b.com" {
		t.Fatalf("BusinessDomains = %+v, %v", settings, err)
	}
	checkDomainRequest(t, got, "/wxa/get_effective_webviewdomain", "authorizer", map[string]any{})
	c = serve(t, `{"effective_webviewdomain":[]}`, &capture{})
	settings, err = c.BusinessDomains(t.Context(), "authorizer")
	if err != nil || settings == nil || settings.Configured != nil || settings.Effective == nil || len(settings.Effective) != 0 {
		t.Fatalf("missing configured = %+v, %v", settings, err)
	}

	for _, action := range []string{"add", "delete"} {
		var got capture
		c := serve(t, `{"errcode":0}`, &got)
		if err := c.ChangeBusinessDomains(t.Context(), "authorizer", action, []string{"https://a.com", "https://b.com"}); err != nil {
			t.Fatal(err)
		}
		checkDomainRequest(t, got, "/wxa/setwebviewdomain", "authorizer", map[string]any{
			"action": action, "webviewdomain": []any{"https://a.com", "https://b.com"},
		})
	}
}

func TestPrivacyMetadataAndSDKRoundTrip(t *testing.T) {
	var got capture
	sdk := `[{"sdk_name":"地图","sdk_biz_name":"测试主体","sdk_list":[{"privacy_key":"Location","privacy_text":"显示地图"}]}]`
	c := serve(t, `{"privacy_desc":{"privacy_desc_list":[{"privacy_key":"PhoneNumber","privacy_desc":"手机号"}]},"sdk_privacy_info_list":`+sdk+`}`, &got)
	setting, err := c.GetPrivacySetting(context.Background(), "auth-token")
	if err != nil || len(setting.Descriptions.Items) != 1 || setting.Descriptions.Items[0] != (wxopen.PrivacyDescription{Key: "PhoneNumber", Label: "手机号"}) {
		t.Fatalf("GetPrivacySetting = %+v, %v", setting, err)
	}
	if err := c.SetPrivacySetting(context.Background(), "auth-token", setting.OwnerSetting, []wxopen.PrivacySettingItem{}, setting.SDKPrivacy); err != nil {
		t.Fatal(err)
	}
	if got.body["sdk_privacy_info_list"] == nil || got.body["setting_list"] == nil {
		t.Fatalf("missing SDK or explicit empty setting_list: %+v", got.body)
	}
}

func TestUploadPrivacyFileUsesWeChatMultipartContract(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/cgi-bin/component/uploadprivacyextfile" || r.URL.Query().Get("access_token") != "auth-token" {
			t.Errorf("unexpected upload endpoint: %s %s", r.Method, r.URL.Path)
		}
		file, header, err := r.FormFile("file")
		if err != nil {
			t.Error(err)
			return
		}
		defer file.Close() //nolint:errcheck // 只读文件
		content, err := io.ReadAll(file)
		if err != nil || header.Filename != "policy.txt" || string(content) != "补充说明" {
			t.Errorf("file = %s, %q, %v", header.Filename, content, err)
		}
		_, _ = io.WriteString(w, `{"errcode":0,"ext_file_media_id":"2112311471891169280"}`)
	}))
	t.Cleanup(srv.Close)
	c := wxopen.NewClient(wxopen.WithBaseURL(srv.URL))
	id, err := c.UploadPrivacyFile(context.Background(), "auth-token", "policy.txt", strings.NewReader("补充说明"))
	if err != nil || id != "2112311471891169280" {
		t.Fatalf("UploadPrivacyFile = %q, %v", id, err)
	}
}

func TestGetQRCodeReturnsBinary(t *testing.T) {
	png := []byte{0x89, 'P', 'N', 'G', 0x0d}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("path") != "pages/index" {
			t.Errorf("path 参数 = %q", r.URL.Query().Get("path"))
		}
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(png)
	}))
	defer srv.Close()

	c := wxopen.NewClient(wxopen.WithBaseURL(srv.URL))
	body, ct, err := c.GetQRCode(context.Background(), "auth-token", "pages/index")
	if err != nil {
		t.Fatalf("GetQRCode() error = %v", err)
	}
	if string(body) != string(png) || ct != "image/jpeg" {
		t.Errorf("body=%v ct=%q", body, ct)
	}
}

// 失败时微信仍回 JSON（HTTP 200 + errcode）。不探这一层，
// 前端会拿到一张"内容是错误 JSON 的图片"。
func TestGetQRCodeDetectsJSONError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"errcode":85002,"errmsg":"no template"}`))
	}))
	defer srv.Close()

	c := wxopen.NewClient(wxopen.WithBaseURL(srv.URL))
	_, _, err := c.GetQRCode(context.Background(), "auth-token", "")

	var apiErr *wxopen.APIError
	if !errors.As(err, &apiErr) || apiErr.ErrCode != 85002 {
		t.Fatalf("err = %v, want APIError 85002", err)
	}
}

func TestPrivacySettingRoundTrip(t *testing.T) {
	var got capture
	c := serve(t, `{"errcode":0,"code_exist":1,"privacy_list":["UserInfo"],
		"setting_list":[{"privacy_key":"UserInfo","privacy_text":"用于展示昵称"}],
		"owner_setting":{"contact_email":"a@b.com"}}`, &got)

	ps, err := c.GetPrivacySettingForVersion(context.Background(), "auth-token", wxopen.PrivacyOnline)
	if err != nil {
		t.Fatalf("GetPrivacySetting() error = %v", err)
	}
	if got.path != "/cgi-bin/component/getprivacysetting" {
		t.Errorf("path = %s", got.path)
	}
	if got.body["privacy_ver"] != float64(1) {
		t.Errorf("privacy_ver = %v, want 1", got.body["privacy_ver"])
	}
	if ps.CodeExist != 1 || ps.OwnerSetting.ContactEmail != "a@b.com" ||
		len(ps.SettingList) != 1 {
		t.Errorf("ps = %+v", ps)
	}
}

func TestSetPrivacySettingSendsRetentionOnlyWhenProvided(t *testing.T) {
	for _, tc := range []struct {
		name      string
		retention string
	}{
		{name: "留空"},
		{name: "填写天数", retention: "30天"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got capture
			c := serve(t, `{"errcode":0}`, &got)
			owner := wxopen.PrivacyOwnerSetting{StoreExpireTimestamp: tc.retention}
			if err := c.SetPrivacySetting(context.Background(), "auth-token", owner, nil, nil); err != nil {
				t.Fatalf("SetPrivacySetting() error = %v", err)
			}
			settings := got.body["owner_setting"].(map[string]any)
			value, present := settings["store_expire_timestamp"]
			if tc.retention == "" && present {
				t.Errorf("空保存期限应省略，发送了 %q", value)
			}
			if tc.retention != "" && value != tc.retention {
				t.Errorf("保存期限 = %v，期望 %q", value, tc.retention)
			}
		})
	}
}

func TestGetUserPhoneNumberUnwrapsPhoneInfo(t *testing.T) {
	var got capture
	c := serve(t, `{"errcode":0,"phone_info":{"phoneNumber":"+8613800000000","purePhoneNumber":"13800000000"}}`, &got)

	info, err := c.GetUserPhoneNumber(context.Background(), "auth-token", "code-1")
	if err != nil {
		t.Fatalf("GetUserPhoneNumber() error = %v", err)
	}
	if got.body["code"] != "code-1" {
		t.Errorf("body = %v", got.body)
	}
	if info.PurePhoneNumber != "13800000000" {
		t.Errorf("info = %+v", info)
	}
}

// 这个接口的参数全在 query 上，请求体为空 —— 与本包其它 POST 不同。
func TestGetUserEncryptKeyPutsParamsInQuery(t *testing.T) {
	var got capture
	c := serve(t, `{"errcode":0,"key_info_list":[{"encrypt_key":"k","version":1,"expire_in":600,"iv":"iv"}]}`, &got)

	keys, err := c.GetUserEncryptKey(context.Background(), "auth-token", "openid-1", "sig", "hmac_sha256")
	if err != nil {
		t.Fatalf("GetUserEncryptKey() error = %v", err)
	}
	if got.query["openid"][0] != "openid-1" || got.query["sig_method"][0] != "hmac_sha256" {
		t.Errorf("query = %v", got.query)
	}
	if len(keys) != 1 || keys[0].EncryptKey != "k" {
		t.Errorf("keys = %+v", keys)
	}
}

func TestAddTemplateRequiresExplicitResult(t *testing.T) {
	var got capture
	client := serve(t, `{}`, &got)
	if err := client.AddToTemplate(t.Context(), "comp-token", 0, 0); err == nil {
		t.Fatal("missing errcode reported as success")
	}
}

func TestTemplateListRequiresAuthoritativeArray(t *testing.T) {
	for _, body := range []string{`{"errcode":0}`, `{"errcode":0,"template_list":null}`, `{"errcode":0,"template_list":[{}]}`} {
		var got capture
		client := serve(t, body, &got)
		if _, err := client.GetTemplateList(t.Context(), "comp-token", 0); err == nil {
			t.Fatalf("accepted incomplete snapshot %s", body)
		}
	}
	var got capture
	client := serve(t, `{"errcode":0,"template_list":[]}`, &got)
	if list, err := client.GetTemplateList(t.Context(), "comp-token", 0); err != nil || len(list) != 0 {
		t.Fatalf("explicit empty list = %v, %v", list, err)
	}
}

func TestReleaseRequiresExplicitSuccess(t *testing.T) {
	for _, body := range []string{"", "<html></html>", `{}`, `{"errcode":null}`, `{"errcode":85001}`, `{"errcode":85001,"errmsg":{}}`} {
		if err := serve(t, body, &capture{}).Release(t.Context(), "token"); err == nil {
			t.Errorf("误判发布成功 %q", body)
		}
	}
	if err := serve(t, `{"errcode":0,"errmsg":"ok"}`, &capture{}).Release(t.Context(), "token"); err != nil {
		t.Fatal(err)
	}
}

func TestLatestAuditRequiresExplicitStatus(t *testing.T) {
	for _, body := range []string{`{"errcode":0,"auditid":11}`, `{"errcode":0,"auditid":11,"status":null}`, `{"errcode":0,"status":0}`, `{"auditid":11,"status":0}`, `{"errcode":85001,"errmsg":{},"auditid":11,"status":0}`} {
		if _, err := serve(t, body, &capture{}).GetLatestAuditStatus(t.Context(), "token"); err == nil {
			t.Errorf("接受了不完整的审核单 %s", body)
		}
	}
	v, err := serve(t, `{"errcode":0,"auditid":11,"status":0,"user_version":"2.0"}`, &capture{}).GetLatestAuditStatus(t.Context(), "token")
	if err != nil || v.Status != wxopen.AuditStatusSuccess || v.AuditID != 11 || v.UserVersion != "2.0" {
		t.Fatal(err, v)
	}
}
