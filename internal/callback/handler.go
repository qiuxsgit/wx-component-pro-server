package callback

import (
	"io"
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"
)

// maxCallbackBody 限制回调体大小，防止异常大包拖垮进程。
const maxCallbackBody = 64 << 10

// NewGinHandler 返回微信回调的 HTTP 处理器。
//
// [重要] 「/wx 恒返明文 success」自本轮起有了一个**精确定义的例外**（设计 §6.1）：
// 报文已成功解密、已识别、路由到了处理器、处理器返回错误时，回**空 body** 让微信重推。
// 其余一切（验签/解密/解析失败、AppId 不符、幂等命中、无处理器、未配置下推地址）
// 仍恒返 success —— 那些情况重推多少次结果都一样。
// 第三种出口是被动回复：下游给了回复内容时写加密后的 XML 回包。
//
// **该不该重推的判断不在这里**，全部收在 Pipeline.Process 返回的 Result 里：
// 管线是唯一知道「报文识别到哪一步」的地方。
//
// 首参是 resolver 而非 *Pipeline：服务商凭据由 setup 向导写入，进程可能在
// 未初始化状态下就已经在监听端口了，管线要到那之后才存在。
func NewGinHandler(resolve func() *Pipeline, source int8, logger *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		p := resolve()
		if p == nil {
			// 未初始化：没有 EncodingAESKey，解都解不开。
			// 仍回 success —— 回别的会让微信持续重推，把日志刷爆也救不回来。
			logger.Error("callback: 系统尚未初始化，回调已丢弃",
				"source", source, "authorizer_appid", c.Param("appid"))
			c.String(http.StatusOK, "success")
			return
		}

		body, err := io.ReadAll(io.LimitReader(c.Request.Body, maxCallbackBody))
		if err != nil {
			logger.Error("callback: 读取请求体失败", "err", err)
			c.String(http.StatusOK, "success")
			return
		}

		// [重要] 只认 msg_signature，不回退到 signature —— 两者算法不同：
		// msg_signature = SHA1(sort(token, timestamp, nonce, encrypt))（四元，覆盖密文）；
		// signature     = SHA1(sort(token, timestamp, nonce))       （三元，不含 encrypt）。
		// 管线统一按四元算法校验（VerifySignature 需要 encrypt 参与运算），如果真的走到
		// 「拿 signature 当 msg_signature 用」这条路，微信发来的真实 signature 值必然验签
		// 失败——那不是在做兼容，是在制造一个必错的假验证。另外 signature 只证明它自己
		// 等于三元摘要，不覆盖密文，语义上也不能替代 msg_signature。
		// 所以 msg_signature 缺失时不进管线，直接判定为转发链路配置问题。
		sig := c.Query("msg_signature")
		if sig == "" {
			logger.Error("callback: 缺少 msg_signature，请检查转发方是否透传该参数",
				"source", source, "authorizer_appid", c.Param("appid"))
			c.String(http.StatusOK, "success") // 仍回明文 success：不能让微信因非 success 重推。
			return
		}

		in := Incoming{
			Source:          source,
			AuthorizerAppID: c.Param("appid"),
			Signature:       sig,
			Timestamp:       c.Query("timestamp"),
			Nonce:           c.Query("nonce"),
			Body:            body,
		}

		res, err := p.Process(c.Request.Context(), in)
		if err != nil {
			logger.Error("callback: 处理失败",
				"err", err, "source", source, "authorizer_appid", in.AuthorizerAppID,
				"retriable", res.Retriable)
		}

		switch {
		case res.Retriable:
			// 空 body → 微信判为失败 → 5 秒后重推（最多 3 次）。
			c.Status(http.StatusOK)
		case len(res.Reply) > 0:
			c.Data(http.StatusOK, "application/xml; charset=utf-8", res.Reply)
		default:
			c.String(http.StatusOK, "success")
		}
	}
}
