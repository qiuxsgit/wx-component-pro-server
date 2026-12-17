package wxopen_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func TestCategoryEndpoints(t *testing.T) {
	var got capture
	ctx := context.Background()
	c := serve(t, `{"categories":[{"first":1,"second":2,"audit_status":2,"audit_reason":"缺资料"}],"quota":3,"category_limit":5}`, &got)
	list, err := c.Categories(ctx, "auth")
	if err != nil || got.path != "/cgi-bin/wxopen/getcategory" || got.query["access_token"][0] != "auth" || list.Quota != 3 || list.Categories[0].AuditReason != "缺资料" {
		t.Fatal(list, err, got)
	}
	c = serve(t, `{"categories_list":{"categories":[{"id":1,"level":1,"name":"健康"},{"id":2,"level":2,"name":"药店","father":1,"sensitive_type":1,"qualify":{"exter_list":[{"inner_list":[{"name":"许可证"}]}]}}]}}`, &got)
	opts, err := c.CategoryOptions(ctx, "auth")
	if err != nil || got.path != "/cgi-bin/wxopen/getallcategories" || len(opts) != 1 || opts[0].FirstName != "健康" || opts[0].Groups[0][0].Name != "许可证" {
		t.Fatal(opts, err)
	}
	c = serve(t, `{"category_list":[{"first_id":1,"second_id":2,"third_id":3,"third_class":"零售"}]}`, &got)
	audit, err := c.AuditCategories(ctx, "auth")
	if err != nil || got.path != "/wxa/get_category" || audit[0].ThirdID != 3 {
		t.Fatal(audit, err)
	}
}

func TestCategoryMutationPayload(t *testing.T) {
	for _, action := range []string{"add", "modify", "delete"} {
		var got capture
		c := serve(t, `{"errcode":0}`, &got)
		in := wxopen.CategoryInput{First: 1, Second: 2, Certificates: []wxopen.Certificate{{Key: "证书", Value: "temp"}}}
		if err := c.ChangeCategory(t.Context(), "auth", action, in); err != nil {
			t.Fatal(err)
		}
		if got.path != "/cgi-bin/wxopen/"+action+"category" {
			t.Fatal(got)
		}
		body := got.body
		if action == "add" {
			body = body["categories"].([]any)[0].(map[string]any)
		}
		if body["second"] != float64(2) {
			t.Fatal(body)
		}
		if action == "delete" {
			if len(body) != 2 {
				t.Fatal(body)
			}
		} else if body["certicates"].([]any)[0].(map[string]any)["value"] != "temp" {
			t.Fatal(body)
		}
	}
}

func TestUploadCategoryFile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f, _, err := r.FormFile("media")
		if err != nil {
			t.Error(err)
			return
		}
		_ = f.Close()
		if r.URL.Path != "/cgi-bin/media/upload" || r.URL.Query().Get("type") != "image" || r.URL.Query().Get("access_token") != "auth" {
			t.Error(r.URL)
		}
		_, _ = w.Write([]byte(`{"media_id":"temp"}`))
	}))
	defer srv.Close()
	id, err := wxopen.NewClient(wxopen.WithBaseURL(srv.URL)).UploadCategoryFile(t.Context(), "auth", "file.jpg", strings.NewReader("test"))
	if err != nil || id != "temp" {
		t.Fatal(id, err)
	}
}
