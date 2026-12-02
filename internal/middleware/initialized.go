package middleware

import (
	"context"
	"errors"
	"log/slog"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/bootstrap"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
)

// InitializedChecker 是就绪门需要的最小能力，由 bootstrap.Registry 实现。
// 用接口而非具体类型，是为了让门能收任意实现（单测的 fake 也算），
// 签名里不出现 *bootstrap.Registry。
//
// 包体仍 import bootstrap，但只为取 ErrNotInitialized 那一个哨兵**值** ——
// 判「是不是未初始化」必须比对同一个变量，自己再造一个哨兵只会两边对不上。
// 这不是类型耦合，也不会成环：bootstrap 不 import middleware。
type InitializedChecker interface {
	Initialized() bool
	Ready(ctx context.Context) error
}

// RequireInitialized 是 /inner 组的就绪门：系统未初始化时短路成 1005。
//
// 收在中间件里而不是散进六个 handler，是因为「未初始化」对 /inner 的每个端点
// 语义完全一致；散开写只会让六处各自漂移。
//
// [重要] 必须区分「未初始化」与「服务端故障」。Ready → Components 除了
// ErrNotInitialized，还可能返回读库失败、或主密钥解不开密文导致的装配失败。
// 把后两者也说成 1005「系统尚未初始化」，等于让 Java 侧收到一条与事实无关的错误，
// 而服务端一行日志都没有 —— 运维去查 system_config 发现是好的，病根永远查不出。
// 故非哨兵一律记 Error（含 request_id）后回 1003，与其它「服务端没做成」同码。
func RequireInitialized(chk InitializedChecker, logger *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		// 不用 Initialized() 而用 Ready()：后者会读库自愈，
		// 这样别的实例完成 setup 后本实例无需重启就能恢复服务。
		if err := chk.Ready(c.Request.Context()); err != nil {
			if errors.Is(err, bootstrap.ErrNotInitialized) {
				httpx.InnerFail(c, httpx.InnerCodeNotInitialized, "系统尚未初始化")
				c.Abort()
				return
			}
			// err 来自读库或装配，只讲结构性原因（长度、连接、解密失败），不含凭据值。
			logger.Error("middleware: 就绪检查失败，非「未初始化」",
				"err", err,
				"request_id", httpx.RequestID(c),
				"path", c.Request.URL.Path,
			)
			httpx.InnerFail(c, httpx.InnerCodeWechatAPIFailed, "服务端内部错误")
			c.Abort()
			return
		}
		c.Next()
	}
}
