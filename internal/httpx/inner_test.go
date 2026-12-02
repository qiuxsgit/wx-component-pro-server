package httpx_test

import (
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
)

// /inner 是 Java 侧已在调用的历史契约：成功 code=0，失败 code!=0 且 msg 进异常信息。
// 与标准信封的 code:200 刻意不同，不要统一。
func TestInnerEnvelope(t *testing.T) {
	cases := []struct {
		name     string
		handler  gin.HandlerFunc
		wantBody string
	}{
		{
			name:     "成功",
			handler:  func(c *gin.Context) { httpx.InnerOK(c, gin.H{"token": "abc"}) },
			wantBody: `{"code":0,"msg":"","data":{"token":"abc"}}`,
		},
		{
			name: "ticket 未就绪",
			handler: func(c *gin.Context) {
				httpx.InnerFail(c, httpx.InnerCodeTicketNotReady, "component_verify_ticket 尚未就绪")
			},
			wantBody: `{"code":1001,"msg":"component_verify_ticket 尚未就绪","data":null}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := runHandler(tc.handler)

			if w.Code != http.StatusOK {
				t.Fatalf("HTTP status = %d, want 200", w.Code)
			}
			if got := w.Body.String(); got != tc.wantBody {
				t.Fatalf("body = %s, want %s", got, tc.wantBody)
			}
		})
	}
}
