package userapi

import (
	"bytes"
	"context"
	"net/http"
	"path"
	"strings"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
)

// 只在注册时筛选路由模板。沿用同一组权限、审计和业务处理器。
func oaOperationRoute(method, route string) bool {
	const tenantPath = "/tenants/:tid"
	const account = tenantPath + "/authorizers/:appid"
	if method == http.MethodGet {
		switch route {
		case tenantPath, tenantPath + "/authorizers", account, account + "/endpoint",
			tenantPath + "/ai-credits/balance", tenantPath + "/ai-credits/ledger",
			tenantPath + "/projects", tenantPath + "/projects/:pid/nodes", tenantPath + "/projects/:pid/nodes/:nid":
			return true
		}
	}
	return strings.HasPrefix(route, officialContentPath+"/") || strings.HasPrefix(route, account+"/menu/") ||
		route == account+"/auto-reply" || route == account+"/auto-reply/match"
}

type oaOperationKey struct{}

func (a *API) oaOperations(c *gin.Context) {
	var in struct {
		oaSessionRequest
		Method  string            `json:"method"`
		Path    string            `json:"path"`
		Headers map[string]string `json:"headers"`
		Body    []byte            `json:"body"`
	}
	// 11 MiB 的 multipart 上传在签名 JSON 中以 base64 编码。
	if !a.readOARequestLimit(c, &in, 20<<20) {
		return
	}
	ctx := context.WithValue(c.Request.Context(), oaOperationKey{}, in.oaSessionRequest)
	req, err := http.NewRequestWithContext(ctx, in.Method, in.Path, bytes.NewReader(in.Body))
	if err != nil || in.Method == "" || !strings.HasPrefix(in.Path, "/tenants/") ||
		strings.Contains(in.Path, "#") || path.Clean(req.URL.Path) != req.URL.Path ||
		req.URL.EscapedPath() != req.URL.Path {
		fail(c, tenant.ErrForbidden)
		return
	}
	req.RemoteAddr = c.Request.RemoteAddr
	for name, value := range in.Headers {
		switch http.CanonicalHeaderKey(name) {
		case "Accept", "Content-Type", "Range", "X-Ai-Reasoning", "X-Ai-Credits", "X-Ai-Run-Id":
			if strings.ContainsAny(value, "\r\n") {
				httpx.ErrorL(c, 400, "请求格式无效")
				return
			}
			req.Header.Set(name, value)
		}
	}
	req.Header.Set("X-Workspace-Request", "1")
	a.oaRoutes.ServeHTTP(c.Writer, req)
}

func (a *API) requireOAOperator(c *gin.Context) {
	c.Set(httpx.RequestIDKey, c.Writer.Header().Get("X-Request-ID"))
	in := c.Request.Context().Value(oaOperationKey{}).(oaSessionRequest)
	if in.Binding == "" || c.Param("tid") != in.TenantID || (c.Param("appid") != "" && c.Param("appid") != in.AppID) {
		fail(c, tenant.ErrForbidden)
		c.Abort()
		return
	}
	if _, err := a.resolveOAOperator(c, in); err != nil {
		fail(c, err)
		c.Abort()
		return
	}
	c.Next()
}
