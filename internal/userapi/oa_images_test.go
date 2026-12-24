package userapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-common/accesskey"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/gfs"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/imagejob"
	"github.com/gin-gonic/gin"
)

func TestImageHandlerChecksSignatureAndRejectsReplay(t *testing.T) {
	a := New(Deps{Cache: cache.NewLocal(), OA: OAIntegration{Key: testOAKey, Secret: testOASecret}})
	engine := gin.New()
	const path = "/api/v1/internal/oa/images/jobs/query"
	calls := 0
	engine.POST(path, imageHandler(a, func(context.Context, struct{}) (imagejob.Status, error) {
		calls++
		return imagejob.Status{ID: 21, State: "running"}, nil
	}))
	call := func(headers http.Header) int {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}"))
		req.Header = headers.Clone()
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, req)
		var out response
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || strings.Contains(w.Body.String(), "private-value") {
			t.Fatal("invalid or unsanitized response")
		}
		if out.Code == 200 && !strings.Contains(string(out.Data), `"id":"21"`) {
			t.Fatal("missing model metadata")
		}
		return out.Code
	}
	req := httptest.NewRequest(http.MethodPost, path, nil)
	if call(req.Header) != 401 {
		t.Fatal("unsigned request accepted")
	}
	if err := accesskey.NewSigner(testOAKey, testOASecret).Sign(req, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if call(req.Header) != 200 || call(req.Header) != 401 || calls != 1 {
		t.Fatalf("model reads = %d", calls)
	}
}

func TestImageRoutesRequireServiceSignature(t *testing.T) {
	a := New(Deps{OA: OAIntegration{Key: testOAKey, Secret: testOASecret}, ImageJobs: &imagejob.Service{}})
	engine := gin.New()
	a.Register(engine.Group("/api/v1"))
	for _, old := range []string{"model", "begin", "entry", "finish", "submit", "generate", "query", "download"} {
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/internal/oa/images/"+old, nil))
		if w.Code != 404 {
			t.Fatalf("retired route %s still available", old)
		}
	}
	for _, path := range []string{"quote", "jobs", "jobs/query"} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/internal/oa/images/"+path, nil)
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, req)
		var out response
		if json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Code != 401 {
			t.Fatalf("%s = %s", path, w.Body)
		}
	}
}

func TestOAStorageRequiresBoundWorkspace(t *testing.T) {
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"data":{"val":"https://media.example.com/wxcp-draft-assets/1/img.png"}}`))
	}))
	defer files.Close()
	client, err := gfs.New(gfs.Config{URL: files.URL, AppID: "app", AppSecret: "secret", PublicReadSecret: "read"})
	if err != nil {
		t.Fatal(err)
	}
	stores := &oaTestStores{row: authorizer.Profile{AppID: "wx_a"}, binding: "bound"}
	r := gin.New()
	a := New(Deps{Cache: cache.NewLocal(), OA: OAIntegration{Key: testOAKey, Secret: testOASecret, Profiles: stores, GFS: func(context.Context) (*gfs.Client, error) { return client, nil }}})
	a.Register(r.Group("/api/v1"))
	for _, tc := range []struct {
		tenant, binding, path string
		code                  int
	}{
		{"1", "bound", "", 200}, {"2", "bound", "", 403}, {"1", "old", "", 403},
		{"1", "bound", "wxcp-draft-assets/1/{{uuid}}.jpg", 200}, {"1", "bound", "wxcp-draft-assets/2/{{uuid}}.jpg", 400},
	} {
		in := map[string]string{"tenant_id": tc.tenant, "appid": "wx_a", "binding": tc.binding, "Origin": client.Origin(), "Path": tc.path}
		if tc.path == "" {
			in["FileID"] = "9007199254740993"
			in["Use"] = "preview"
		}
		body, _ := json.Marshal(in)
		req := httptest.NewRequest("POST", "/api/v1/internal/oa/storage", bytes.NewReader(body))
		if err := accesskey.NewSigner(testOAKey, testOASecret).Sign(req, body); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var res response
		if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || res.Code != tc.code {
			t.Fatalf("bad scope handling: %+v %s", tc, w.Body)
		}
	}
}
