package adminapi

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/dispatch"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

// dispatch.go 收「授权方事件下推配置」这一件事的四个端点。
//
// 单独成文件而不是塞进 authorizers.go：四个端点共用同一套错误分流（endpointFail），
// 拆开挂会让那几个调用方隔着一整个文件各自漂移 —— 与 tokens.go 同理由。
func (a *API) registerDispatch(g *gin.RouterGroup) {
	g.GET("/authorizers/:appid/endpoint", a.getEndpoint)
	a.write(g, http.MethodPut, "/authorizers/:appid/endpoint", string(tenantperm.DispatchManage), a.putEndpoint)
	a.write(g, http.MethodPost, "/authorizers/:appid/endpoint/secret", string(tenantperm.DispatchManage), a.rotateEndpointSecret)
	a.write(g, http.MethodDelete, "/authorizers/:appid/endpoint", string(tenantperm.DispatchManage), a.deleteEndpoint)
}

// endpointView 是下推配置的出参形状，逐字段显式构造。
//
// [重要] secret_masked 而不是 secret：字段名本身就说明这里出的是掩码。
// 明文只在 PUT 首次创建与 POST /secret 的响应里出，且那两处用的是**另一个字段名**
// （secret），谁在读代码时都能看出这两件事不是一回事。
func endpointView(ep *dispatch.Endpoint) gin.H {
	return gin.H{
		"authorizer_appid": ep.AuthorizerAppID,
		"url":              ep.URL,
		"secret_masked":    ep.Secret,
		"enabled":          ep.Enabled,
		"created_at":       ep.CreatedAt,
		"updated_at":       ep.UpdatedAt,
	}
}

// getEndpoint 返回下推配置。
//
// **未配置返回 data: null 而非 404**：「这个账号还没配下推」是前端要正常渲染的一种
// 页面状态（表单空着等人填），不是一次请求错误。回 404 会让页面把它当失败处理，
// 使用者看到的是一条报错而不是一个空表单。
func (a *API) getEndpoint(c *gin.Context) { a.getEndpointFor(c, nil) }

func (a *API) getEndpointFor(c *gin.Context, tid *int64) {
	appID, ok := appIDParam(c)
	if !ok {
		return
	}

	svc := a.d.Registry.Endpoints()
	var ep *dispatch.Endpoint
	var err error
	if tid == nil {
		ep, err = svc.Get(c.Request.Context(), appID)
	} else {
		ep, err = svc.GetForTenant(c.Request.Context(), *tid, appID)
	}
	if errors.Is(err, dispatch.ErrNoEndpoint) {
		httpx.OK(c, nil)
		return
	}
	if err != nil {
		a.endpointFail(c, "获取事件下推配置失败", err)
		return
	}
	httpx.OK(c, endpointView(ep))
}

// putEndpointRequest 是 PUT 的请求体。
//
// Enabled 用指针：不带这个字段时默认**启用**。若用裸 bool，前端漏传就静默变成
// 「配好了但没开」，表现是消息一条都不下推而界面看着正常。
type putEndpointRequest struct {
	URL          string `json:"url"`
	Enabled      *bool  `json:"enabled"`
	AllowPrivate bool   `json:"allow_private"`
}

// putEndpoint 保存地址与启用状态；首次创建时在响应里**明文返回密钥一次**。
//
// 那条明文与「任何端点都不返回 token」的铁律不冲突，边界的完整论证在
// dispatch.Service.RotateSecret 的注释里 —— 改这块之前先读它。
func (a *API) putEndpoint(c *gin.Context) {
	a.saveEndpoint(c, nil)
}

func (a *API) saveEndpoint(c *gin.Context, tid *int64) {
	appID, ok := appIDParam(c)
	if !ok {
		return
	}

	var req putEndpointRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "请求体格式不正确："+err.Error())
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	endpoints := a.d.Registry.Endpoints()
	ctx := c.Request.Context()
	var res *dispatch.SaveResult
	var err error
	switch {
	case tid != nil:
		res, err = endpoints.SaveForTenant(ctx, *tid, appID, req.URL, enabled)
	case req.AllowPrivate:
		res, err = endpoints.SaveAllowPrivate(ctx, appID, req.URL, enabled)
	default:
		res, err = endpoints.Save(ctx, appID, req.URL, enabled)
	}
	if err != nil {
		a.endpointFail(c, "保存事件下推配置失败", err)
		return
	}

	out := endpointView(res.Endpoint)
	if res.Created {
		// 只有这一次。后续更新不带 secret 字段 —— 不是空串，是没有这个键。
		out["secret"] = res.Secret
	}
	a.d.Logger.Info("adminapi: 事件下推配置已保存",
		"appid", appID, "url", res.Endpoint.URL, "enabled", enabled,
		"created", res.Created, "operator", adminsession.Subject(c))
	httpx.OK(c, out)
}

// rotateEndpointSecret 重置签名密钥，明文返回一次。
//
// 它是 POST 而不是 PUT：每次调用都换一把新钥匙，是有真实副作用的动作，
// 不是幂等的「把配置改成这样」。
func (a *API) rotateEndpointSecret(c *gin.Context) { a.rotateEndpointFor(c, nil) }
func (a *API) rotateEndpointFor(c *gin.Context, tid *int64) {
	appID, ok := appIDParam(c)
	if !ok {
		return
	}

	endpoints := a.d.Registry.Endpoints()
	var secret string
	var err error
	if tid != nil {
		secret, err = endpoints.RotateForTenant(c.Request.Context(), *tid, appID)
	} else {
		secret, err = endpoints.RotateSecret(c.Request.Context(), appID)
	}
	if err != nil {
		a.endpointFail(c, "重置下推密钥失败", err)
		return
	}
	// 只记「换过了」，绝不记值 —— 连前 4 位都不记：它的用途就是签名，前缀本身无排障价值。
	a.d.Logger.Info("adminapi: 事件下推密钥已重置",
		"appid", appID, "operator", adminsession.Subject(c))
	httpx.OK(c, gin.H{"secret": secret, "secret_masked": dispatch.MaskSecret(secret)})
}

// deleteEndpoint 删除配置。
//
// 这是**删**不是停用：删会连带删掉密钥，下游得重新配一遍。临时停推改 enabled。
func (a *API) deleteEndpoint(c *gin.Context) { a.deleteEndpointFor(c, nil) }
func (a *API) deleteEndpointFor(c *gin.Context, tid *int64) {
	appID, ok := appIDParam(c)
	if !ok {
		return
	}

	endpoints := a.d.Registry.Endpoints()
	var err error
	if tid != nil {
		err = endpoints.DeleteForTenant(c.Request.Context(), *tid, appID)
	} else {
		err = endpoints.Delete(c.Request.Context(), appID)
	}
	if err != nil {
		a.endpointFail(c, "删除事件下推配置失败", err)
		return
	}
	a.d.Logger.Info("adminapi: 事件下推配置已删除",
		"appid", appID, "operator", adminsession.Subject(c))
	httpx.NoData(c)
}

// endpointFail 把下推配置路径上的错误翻成状态码。形状对齐 tokenFail / mpFail。
func (a *API) endpointFail(c *gin.Context, msg string, err error) {
	var invalidURL *dispatch.InvalidURLError
	switch {
	case errors.Is(err, authorizer.ErrNotFound):
		httpx.ErrorS(c, httpx.SubNotFound, "资源不存在")
	case errors.Is(err, dispatch.ErrNoEndpoint):
		// 走到这里的是 PUT 之外的三个端点：没有配置就没什么可重置或删除的。
		httpx.ErrorL(c, http.StatusNotFound, "该授权方尚未配置事件下推地址")
	case errors.As(err, &invalidURL):
		// 校验失败的原文就是给人看的（哪一条规则没过），原样带出去。
		httpx.ErrorL(c, http.StatusBadRequest, "下推地址不合法："+invalidURL.Reason)
	default:
		httpx.Fail(c, http.StatusInternalServerError, msg, err)
	}
}
