// Package httpx 收口 HTTP 响应写法。业务代码禁止手写响应信封。
package httpx

import (
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"
)

// RequestIDKey 是 RequestID 中间件写进 gin.Context 的键名。
const RequestIDKey = "request_id"

type successEnvelope struct {
	Code int `json:"code"`
	Data any `json:"data"`
}

type errorEnvelope struct {
	Code      int    `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"requestId"`
}

// OK 写成功响应：{"code":200,"data":...}
func OK(c *gin.Context, data any) {
	c.JSON(http.StatusOK, successEnvelope{Code: http.StatusOK, Data: data})
}

// Created 写创建成功响应：{"code":201,"data":...}
func Created(c *gin.Context, data any) {
	c.JSON(http.StatusOK, successEnvelope{Code: http.StatusCreated, Data: data})
}

// NoData 写无内容响应（原 204 语义）：{"code":200,"data":null}
func NoData(c *gin.Context) {
	c.JSON(http.StatusOK, successEnvelope{Code: http.StatusOK, Data: nil})
}

// ErrorL 写客户端错误（400/401/404/429）。HTTP 状态仍为 200。
func ErrorL(c *gin.Context, code int, message string) {
	c.JSON(http.StatusOK, errorEnvelope{
		Code:      code,
		Message:   message,
		RequestID: RequestID(c),
	})
}

// Fail 写服务端意外失败（500）。必须传入真实 err —— 由本函数记录
// 含 request_id 的 slog.Error 后再写信封。禁止对 500 直接用 ErrorL 而丢掉 err。
func Fail(c *gin.Context, code int, message string, err error) {
	rid := RequestID(c)
	slog.Error("request failed",
		"request_id", rid,
		"path", c.Request.URL.Path,
		"code", code,
		"err", err,
	)
	c.JSON(http.StatusOK, errorEnvelope{Code: code, Message: message, RequestID: rid})
}

// RequestID 取出本次请求的追踪 ID，未注入时返回空串。
func RequestID(c *gin.Context) string {
	if v, ok := c.Get(RequestIDKey); ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}
