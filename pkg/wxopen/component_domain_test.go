package wxopen_test

import (
	"errors"
	"reflect"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func checkDomainRequest(t *testing.T, got capture, path, token string, body map[string]any) {
	t.Helper()
	if got.method != "POST" || got.path != path || !reflect.DeepEqual(got.query, map[string][]string{"access_token": {token}}) || !reflect.DeepEqual(got.body, body) {
		t.Errorf("request = %+v, want POST %s with %v", got, path, body)
	}
}

func TestComponentDomains(t *testing.T) {
	var got capture
	c := serve(t, `{"errcode":0,"testing_wxa_server_domain":"a.example.com;b.example.com:443","published_wxa_server_domain":""}`, &got)
	list, err := c.ModifyComponentDomains(t.Context(), "component", "server", "get", nil, false)
	if err != nil || list == nil || !reflect.DeepEqual(list.Testing, []string{"a.example.com", "b.example.com:443"}) ||
		list.Published == nil || len(list.Published) != 0 {
		t.Fatalf("server get = %+v, %v", list, err)
	}
	checkDomainRequest(t, got, "/cgi-bin/component/modify_wxa_server_domain", "component", map[string]any{"action": "get"})

	for _, together := range []bool{false, true} {
		var got capture
		c := serve(t, `{"errcode":0,"testing_wxa_jump_h5_domain":"a.com;b.com"}`, &got)
		list, err := c.ModifyComponentDomains(t.Context(), "component", "business", "add", []string{"a.com", "b.com"}, together)
		if err != nil || list == nil || !reflect.DeepEqual(list.Testing, []string{"a.com", "b.com"}) || list.Published != nil {
			t.Fatalf("business add = %+v, %v", list, err)
		}
		want := map[string]any{"action": "add", "wxa_jump_h5_domain": "a.com;b.com", "is_modify_published_together": together}
		checkDomainRequest(t, got, "/cgi-bin/component/modify_wxa_jump_domain", "component", want)
	}

	var failed capture
	c = serve(t, `{"errcode":9410016,"errmsg":"invalid","invalid_wxa_server_domain":"bad.com;other.com"}`, &failed)
	list, err = c.ModifyComponentDomains(t.Context(), "component", "server", "set", []string{"bad.com", "other.com"}, false)
	var apiErr *wxopen.APIError
	if !errors.As(err, &apiErr) || apiErr.ErrCode != 9410016 || list == nil || !reflect.DeepEqual(list.Invalid, []string{"bad.com", "other.com"}) {
		t.Fatalf("invalid = %+v, %v", list, err)
	}
	if failed.body["wxa_server_domain"] != "bad.com;other.com" {
		t.Errorf("server set = %+v", failed.body)
	}
}

func TestDomainConfirmFile(t *testing.T) {
	var got capture
	c := serve(t, `{"errcode":0,"file_name":"MP_verify_test.txt","file_content":" verify\r\n"}`, &got)
	file, err := c.DomainConfirmFile(t.Context(), "component")
	if err != nil || file == nil || file.FileName != "MP_verify_test.txt" || file.FileContent != " verify\r\n" {
		t.Fatalf("DomainConfirmFile = %+v, %v", file, err)
	}
	checkDomainRequest(t, got, "/cgi-bin/component/get_domain_confirmfile", "component", map[string]any{})
}
