package httpx

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// /inner 的错误码：固定小集合，不复用 HTTP 状态码，避免与 code:0 语义混淆。
const (
	InnerCodeOK                 = 0
	InnerCodeTicketNotReady     = 1001
	InnerCodeAuthorizerNotFound = 1002
	InnerCodeWechatAPIFailed    = 1003
	InnerCodeBadRequest         = 1004
	InnerCodeNotInitialized     = 1005
)

// InnerCodeKey / InnerMsgKey 是本次 /inner 请求的信封码与信封 msg 在 gin.Context 里的键。
//
// [重要] InnerOK / InnerFail 顺手埋这两个值，是为了让令牌审计中间件能在 c.Next() 之后
// 拿到本次请求的结果，而不必让每个 handler 各自 c.Set。
// innerapi.authorizerAccessToken 有四个返回分支，散开写迟早漏掉新增的那个；
// 埋在信封函数里，所有 /inner handler 自动带上。
const (
	InnerCodeKey = "inner_code"
	InnerMsgKey  = "inner_msg"
)

// innerEnvelope 是 Java 侧 WxcUtils 已在解析的历史契约，字段名与顺序不可改。
type innerEnvelope struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data any    `json:"data"`
}

// InnerOK 写 /inner 成功响应：{"code":0,"msg":"","data":...}
func InnerOK(c *gin.Context, data any) {
	c.Set(InnerCodeKey, InnerCodeOK)
	c.JSON(http.StatusOK, innerEnvelope{Code: InnerCodeOK, Msg: "", Data: data})
}

// InnerFail 写 /inner 失败响应。调用方（Java）见 code != 0 即抛异常，msg 进错误信息。
func InnerFail(c *gin.Context, code int, msg string) {
	c.Set(InnerCodeKey, code)
	c.Set(InnerMsgKey, msg)
	c.JSON(http.StatusOK, innerEnvelope{Code: code, Msg: msg, Data: nil})
}
