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
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/filestorage"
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
	client, err := filestorage.New(nil, nil, nil, cache.NewLocal()).Test(t.Context(), filestorage.Config{
		Provider: "gfs", URL: "https://files.example.com", AppID: "app", Secret: "secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	stores := &oaTestStores{row: authorizer.Profile{AppID: "wx_a"}, binding: "bound"}
	r := gin.New()
	a := New(Deps{Cache: cache.NewLocal(), OA: OAIntegration{Key: testOAKey, Secret: testOASecret, Profiles: stores, Storage: func(context.Context) (*filestorage.Service, error) { return client, nil }}})
	a.Register(r.Group("/api/v1"))
	for _, tc := range []struct {
		tenant, binding, use string
		code                 int
	}{
		{"1", "bound", "prepare", 200}, {"2", "bound", "prepare", 403}, {"1", "old", "preview", 403}, {"1", "old", "fetch", 403}, {"1", "bound", "fetch", 400},
		{"1", "bound", "", 400}, {"1", "bound", "wechat", 400}, {"1", "bound", "other", 400},
	} {
		in := map[string]any{"tenant_id": tc.tenant, "appid": "wx_a", "binding": tc.binding, "use": tc.use, "actor_id": "7", "size": 123, "content_type": "image/png", "name": "cover.png"}
		body, _ := json.Marshal(in)
		req := httptest.NewRequest("POST", "/api/v1/internal/oa/storage", bytes.NewReader(body))
		if err := accesskey.NewSigner(testOAKey, testOASecret).Sign(req, body); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var res response
		if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || res.Code != tc.code || tc.code == 200 && !strings.Contains(string(res.Data), `"ticket":`) {
			t.Fatalf("bad scope handling: %+v %s", tc, w.Body)
		}
	}
}

func TestOAStorageDistinguishesChangedSourceFromInvalidReceipt(t *testing.T) {
	for err, want := range map[error]string{filestorage.ErrOrigin: "origin", filestorage.ErrInvalid: "invalid"} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		oaStorageError(c, err)
		if !strings.Contains(w.Body.String(), `"error":"`+want+`"`) {
			t.Fatalf("%v: %s", err, w.Body)
		}
	}
}
