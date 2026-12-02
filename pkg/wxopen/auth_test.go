package wxopen_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func TestCreatePreAuthCode(t *testing.T) {
	var gotBody map[string]string
	var gotToken string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/cgi-bin/component/api_create_preauthcode" {
			t.Errorf("path = %s", r.URL.Path)
		}
		gotToken = r.URL.Query().Get("component_access_token")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		_, _ = w.Write([]byte(`{"pre_auth_code":"pac123","expires_in":600}`))
	}))
	defer srv.Close()

	c := wxopen.NewClient(wxopen.WithBaseURL(srv.URL))

	code, expiresIn, err := c.CreatePreAuthCode(context.Background(), "ctok", "wxcomp")
	if err != nil {
		t.Fatalf("CreatePreAuthCode() error = %v", err)
	}
	if code != "pac123" || expiresIn != 600 {
		t.Fatalf("= %q/%d, want pac123/600", code, expiresIn)
	}
	if gotToken != "ctok" {
		t.Fatalf("component_access_token 应在 query, got %q", gotToken)
	}
	if gotBody["component_appid"] != "wxcomp" {
		t.Fatalf("请求体 = %v, want component_appid=wxcomp", gotBody)
	}
}

func TestQueryAuthParsesNestedShape(t *testing.T) {
	// 微信这个响应是**嵌套**的：authorization_info 里才是真正的字段。
	// 解析层级写错会得到全零值而不报错——所以必须断言解析结果。
	//
	// [重要] 同时必须断言**发出去的请求体**：请求字段名写错 = 微信拒绝 = 每一次授权
	// 都换不到 refresh_token，而 refresh_token 不可再生、这条路径也不可重来。
	// 只断言响应解析的用例守不住这一点——把 json tag 改成 authorizationcode 照样绿。
	var gotBody map[string]string
	var gotToken string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/cgi-bin/component/api_query_auth" {
			t.Errorf("path = %s", r.URL.Path)
		}
		gotToken = r.URL.Query().Get("component_access_token")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		_, _ = w.Write([]byte(`{"authorization_info":{
			"authorizer_appid":"wxauth",
			"authorizer_access_token":"atok",
			"authorizer_refresh_token":"rtok",
			"expires_in":7200,
			"func_info":[{"funcscope_category":{"id":1}},{"funcscope_category":{"id":15}}]
		}}`))
	}))
	defer srv.Close()

	c := wxopen.NewClient(wxopen.WithBaseURL(srv.URL))

	got, err := c.QueryAuth(context.Background(), "ctok", "wxcomp", "authcode")
	if err != nil {
		t.Fatalf("QueryAuth() error = %v", err)
	}
	if got.AuthorizerAppID != "wxauth" || got.AccessToken != "atok" || got.RefreshToken != "rtok" {
		t.Fatalf("AuthResult = %+v", got)
	}
	if got.ExpiresIn != 7200 {
		t.Fatalf("ExpiresIn = %d, want 7200", got.ExpiresIn)
	}
	// func_info 是 [{funcscope_category:{id:N}}] 这种三层嵌套，最容易解错。
	if len(got.FuncIDs) != 2 || got.FuncIDs[0] != 1 || got.FuncIDs[1] != 15 {
		t.Fatalf("FuncIDs = %v, want [1 15]", got.FuncIDs)
	}
	// 服务商接口的令牌走 component_access_token 查询键，不是 access_token。
	if gotToken != "ctok" {
		t.Fatalf("component_access_token 应在 query, got %q", gotToken)
	}
	// 字段名必须与微信文档一字不差：authorization_code / component_appid。
	if gotBody["authorization_code"] != "authcode" {
		t.Fatalf("请求体 = %v, want authorization_code=authcode", gotBody)
	}
	if gotBody["component_appid"] != "wxcomp" {
		t.Fatalf("请求体 = %v, want component_appid=wxcomp", gotBody)
	}
}

func TestGetAuthorizerInfoKeepsRawSnapshot(t *testing.T) {
	const body = `{"authorizer_info":{
		"nick_name":"测试号","head_img":"http://img","user_name":"gh_abc","alias":"myalias",
		"service_type_info":{"id":2},"verify_type_info":{"id":0},
		"principal_name":"某公司","MiniProgramInfo":{"network":{}}
	},"authorization_info":{"authorizer_appid":"wxauth"}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	c := wxopen.NewClient(wxopen.WithBaseURL(srv.URL))

	got, err := c.GetAuthorizerInfo(context.Background(), "ctok", "wxcomp", "wxauth")
	if err != nil {
		t.Fatalf("GetAuthorizerInfo() error = %v", err)
	}
	if got.NickName != "测试号" || got.UserName != "gh_abc" || got.PrincipalName != "某公司" {
		t.Fatalf("AuthorizerInfo = %+v", got)
	}
	// service_type / verify_type 是 {id:N} 的嵌套形态。
	if got.ServiceType != 2 || got.VerifyType != 0 {
		t.Fatalf("ServiceType/VerifyType = %d/%d, want 2/0", got.ServiceType, got.VerifyType)
	}
	// Raw 必须是完整快照——微信加字段时靠它兜住，不能只存解析过的部分。
	if len(got.Raw) == 0 {
		t.Fatal("Raw 为空，快照丢失")
	}
	var probe map[string]any
	if err := json.Unmarshal(got.Raw, &probe); err != nil {
		t.Fatalf("Raw 不是合法 JSON: %v", err)
	}
	if _, ok := probe["MiniProgramInfo"]; !ok {
		t.Fatal("Raw 快照丢了 MiniProgramInfo——未解析的字段也必须保留")
	}
}

// 权限集挂在平级的 authorization_info 上，**不在** authorizer_info 快照里。
// 这是授权完成后补权限集的唯一来源（QueryAuth 要 auth_code，那时已经没有了）。
func TestGetAuthorizerInfoParsesFuncInfo(t *testing.T) {
	const body = `{"authorizer_info":{"nick_name":"测试号"},
		"authorization_info":{"authorizer_appid":"wxauth","func_info":[
			{"funcscope_category":{"id":1}},{"funcscope_category":{"id":15}},{"funcscope_category":{"id":4}}]}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	c := wxopen.NewClient(wxopen.WithBaseURL(srv.URL))

	got, err := c.GetAuthorizerInfo(context.Background(), "ctok", "wxcomp", "wxauth")
	if err != nil {
		t.Fatalf("GetAuthorizerInfo() error = %v", err)
	}
	// 顺序按微信返回原样保留，不排序——func_ids 落 JSON 列，原样存回原样读。
	want := []int{1, 15, 4}
	if len(got.FuncIDs) != len(want) {
		t.Fatalf("FuncIDs = %v, want %v", got.FuncIDs, want)
	}
	for i, id := range want {
		if got.FuncIDs[i] != id {
			t.Fatalf("FuncIDs = %v, want %v", got.FuncIDs, want)
		}
	}
}

// 没有 func_info 时不能报错：微信对某些账号不返回这一段，
// 而账号信息本身仍然有效，为此整条失败就等于用不上补齐。
func TestGetAuthorizerInfoWithoutFuncInfo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"authorizer_info":{"nick_name":"测试号"}}`))
	}))
	defer srv.Close()

	c := wxopen.NewClient(wxopen.WithBaseURL(srv.URL))

	got, err := c.GetAuthorizerInfo(context.Background(), "ctok", "wxcomp", "wxauth")
	if err != nil {
		t.Fatalf("GetAuthorizerInfo() error = %v", err)
	}
	if got.FuncIDs != nil {
		t.Fatalf("FuncIDs = %v, want nil", got.FuncIDs)
	}
	if got.NickName != "测试号" {
		t.Fatalf("NickName = %q", got.NickName)
	}
}

func TestGetAuthorizerList(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"total_count":2,"list":[
			{"authorizer_appid":"wx1","refresh_token":"r1","auth_time":1},
			{"authorizer_appid":"wx2","refresh_token":"r2","auth_time":2}]}`))
	}))
	defer srv.Close()

	c := wxopen.NewClient(wxopen.WithBaseURL(srv.URL))

	appIDs, total, err := c.GetAuthorizerList(context.Background(), "ctok", "wxcomp", 0, 100)
	if err != nil {
		t.Fatalf("GetAuthorizerList() error = %v", err)
	}
	if total != 2 || len(appIDs) != 2 || appIDs[0] != "wx1" || appIDs[1] != "wx2" {
		t.Fatalf("= %v/%d", appIDs, total)
	}
}
