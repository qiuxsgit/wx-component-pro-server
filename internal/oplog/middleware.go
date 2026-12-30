package oplog

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
)

const recordKey = "oplog.record"

// Writer 写入一条操作日志。
type Writer interface {
	Append(context.Context, Record) error
}

// Middleware 从已认证请求提取操作人，并在写接口退出时记录结果。
func Middleware(writer Writer, action string, resolve func(*gin.Context) (Actor, Target), logger *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		switch c.Request.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		default:
			c.Next()
			return
		}
		actor, target := resolve(c)
		record := Record{Actor: actor, Target: target, Action: action, RequestID: httpx.RequestID(c), IP: c.ClientIP()}
		c.Set(recordKey, &record)

		completed := false
		defer func() {
			if record.Actor.ID == 0 || (record.Actor.Type != ActorTenant && record.Actor.Type != ActorPlatform && record.Actor.Type != ActorAccessKey) {
				return
			}
			if record.ErrorCode == 0 {
				record.Result, record.ErrorCode = responseResult(c, completed)
			}
			record.CreatedAt = time.Now()
			ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 2*time.Second)
			defer cancel()
			if err := writer.Append(ctx, record); err != nil {
				logger.ErrorContext(ctx, "operation audit append failed", "request_id", record.RequestID, "action", action, "err", err)
			}
		}()
		c.Next()
		completed = true
	}
}

func responseResult(c *gin.Context, completed bool) (result, errorCode int) {
	code, subCode, ok := httpx.Result(c)
	if !ok {
		// panic 继续交给外层 Recovery，此时它尚未写出 500 信封。
		if !completed || len(c.Errors.ByType(gin.ErrorTypeRender)) > 0 {
			return ResultFailure, http.StatusInternalServerError * 100
		}
		code = c.Writer.Status()
		subCode = code * 100
	}
	if code >= http.StatusOK && code < http.StatusMultipleChoices {
		return ResultSuccess, 0
	}
	return ResultFailure, subCode
}

// SetActor 补充经 handler 验证后的操作人。
func SetActor(c *gin.Context, actor Actor) {
	if v, ok := c.Get(recordKey); ok {
		v.(*Record).Actor = actor
	}
}

// SetTarget 记录 handler 确认的操作目标。
func SetTarget(c *gin.Context, target Target) {
	if v, ok := c.Get(recordKey); ok {
		v.(*Record).Target = target
	}
}

// SetDetail 记录 handler 提供的摘要，调用方负责排除敏感值。
func SetDetail(c *gin.Context, detail map[string]any) {
	if v, ok := c.Get(recordKey); ok {
		v.(*Record).Detail = detail
	}
}

// SetFailure 用于部分成功时仍须返回可恢复数据的操作，避免将未完成的业务记为成功。
func SetFailure(c *gin.Context, subCode int) {
	if v, ok := c.Get(recordKey); ok {
		r := v.(*Record)
		r.Result, r.ErrorCode = ResultFailure, subCode
	}
}
