package userapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-common/accesskey"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/aicredit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"github.com/gin-gonic/gin"
)

func TestImageHandlerChecksSignatureAndRejectsReplay(t *testing.T) {
	a := New(Deps{Cache: cache.NewLocal(), OA: OAIntegration{Key: testOAKey, Secret: testOASecret}})
	engine := gin.New()
	const path = "/api/v1/internal/oa/images/model"
	calls := 0
	engine.POST(path, imageHandler(a, func(context.Context, struct{}) (oaImageModel, error) {
		calls++
		return oaImageModel{SelectedImageModel: oaedit.SelectedImageModel{ID: 21, Key: "private-value", Endpoint: "private-value", HTTPClient: http.DefaultClient}}, nil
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
		if out.Code == 200 && !strings.Contains(string(out.Data), `"ID":21`) {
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
	a := New(Deps{OA: OAIntegration{Key: testOAKey, Secret: testOASecret}, ImageModels: &oaedit.ModelRepository{}, OfficialAICredits: &aicredit.Service{}})
	engine := gin.New()
	a.Register(engine.Group("/api/v1"))
	for _, path := range []string{"model", "quote", "begin", "entry", "finish", "submit", "generate", "query", "download"} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/internal/oa/images/"+path, nil)
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, req)
		var out response
		if json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Code != 401 {
			t.Fatalf("%s = %s", path, w.Body)
		}
	}
}
