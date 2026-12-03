package httpx_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	m.Run()
}

// runHandler 在隔离的 gin 上下文里跑一个 handler，返回响应记录器。
func runHandler(h gin.HandlerFunc) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	h(c)
	return w
}

func TestStandardEnvelopeAlwaysHTTP200(t *testing.T) {
	cases := []struct {
		name     string
		handler  gin.HandlerFunc
		wantBody string
	}{
		{
			name:     "OK",
			handler:  func(c *gin.Context) { httpx.OK(c, gin.H{"n": 1}) },
			wantBody: `{"code":200,"data":{"n":1}}`,
		},
		{
			name:     "Created",
			handler:  func(c *gin.Context) { httpx.Created(c, gin.H{"n": 1}) },
			wantBody: `{"code":201,"data":{"n":1}}`,
		},
		{
			name:     "NoData",
			handler:  func(c *gin.Context) { httpx.NoData(c) },
			wantBody: `{"code":200,"data":null}`,
		},
		{
			name:     "ErrorL",
			handler:  func(c *gin.Context) { httpx.ErrorL(c, http.StatusBadRequest, "参数错误") },
			wantBody: `{"code":400,"subCode":40000,"message":"参数错误","requestId":""}`,
		},
		{
			name:     "ErrorS",
			handler:  func(c *gin.Context) { httpx.ErrorS(c, httpx.SubTenantDisabled, "租户已停用") },
			wantBody: `{"code":403,"subCode":40302,"message":"租户已停用","requestId":""}`,
		},
		{
			name: "Fail",
			handler: func(c *gin.Context) {
				httpx.Fail(c, http.StatusInternalServerError, "操作失败", errors.New("连不上库"))
			},
			wantBody: `{"code":500,"subCode":50000,"message":"操作失败","requestId":""}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := runHandler(tc.handler)

			// 业务接口 HTTP 状态恒 200，真实语义码在信封里。
			if w.Code != http.StatusOK {
				t.Fatalf("HTTP status = %d, want 200", w.Code)
			}
			if got := w.Body.String(); got != tc.wantBody {
				t.Fatalf("body = %s, want %s", got, tc.wantBody)
			}
		})
	}
}
