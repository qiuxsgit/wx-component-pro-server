package wxopen_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func TestDirectRegistration(t *testing.T) {
	for _, tc := range []struct {
		personal, query    bool
		path, action, body string
	}{
		{true, false, "/wxa/component/fastregisterpersonalweapp", "create", `{"new_version":true,"wxuser":"wechat_demo"}`},
		{true, true, "/wxa/component/fastregisterpersonalweapp", "query", `{"new_version":true,"taskid":"task"}`},
		{false, true, "/cgi-bin/component/fastregisterweapp", "search", `{"legal_persona_name":"陈某","legal_persona_wechat":"wechat_demo","name":"企业"}`},
		{false, false, "/cgi-bin/component/fastregisterweapp", "create", `{"code":"123456789","code_type":2,"legal_persona_name":"陈某","legal_persona_wechat":"wechat_demo","name":"企业"}`},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var got map[string]any
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
				t.Error(err)
			}
			raw, _ := json.Marshal(got)
			if r.Method != "POST" || r.URL.Path != tc.path || r.URL.Query().Get("action") != tc.action || r.URL.Query().Get("component_access_token") != "fake" || string(raw) != tc.body {
				t.Errorf("unexpected request: %s %s", r.URL, raw)
			}
			_, _ = w.Write([]byte(`{"errcode":0,"taskid":"task","status":0}`))
		}))
		req := wxopen.RegistrationRequest{Personal: tc.personal, Query: tc.query, WXUser: "wechat_demo", TaskID: "task", Name: "企业", Code: "123456789", CodeType: 2, LegalPersonaName: "陈某", LegalPersonaWechat: "wechat_demo"}
		res, err := wxopen.NewClient(wxopen.WithBaseURL(server.URL)).RegisterMiniProgram(context.Background(), "fake", req)
		server.Close()
		if err != nil || res.TaskID != "task" || res.Status == nil || *res.Status != 0 {
			t.Fatalf("unexpected response: %+v %v", res, err)
		}
	}
}

func TestDirectRegistrationSanitize(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"errcode":86004,"errmsg":"sensitive"}`))
	}))
	defer server.Close()
	_, err := wxopen.NewClient(wxopen.WithBaseURL(server.URL)).RegisterMiniProgram(t.Context(), "token", wxopen.RegistrationRequest{})
	if err == nil || strings.Contains(err.Error(), "sensitive") {
		t.Fatalf("unsanitized error %v", err)
	}
}
