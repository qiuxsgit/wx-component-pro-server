package adminapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mcp"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
)

type MCPTokenManager interface {
	ListTokens(context.Context) ([]mcp.TokenView, error)
	IssueToken(context.Context, int64, mcp.TokenInput) (mcp.IssuedToken, error)
	UpdateToken(context.Context, int64, int64, []string) (mcp.TokenView, error)
	RevokeToken(context.Context, int64, int64) (mcp.TokenView, error)
}

func (a *API) registerMCPTokens(g *gin.RouterGroup) {
	if a.d.MCPTokens == nil {
		return
	}
	tokens := g.Group("/platform/mcp-tokens", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Next()
	}, requireAIOperator)
	tokens.GET("", a.listMCPTokens)
	tokens.GET("/confirmations/:confirmation", a.mcpApproval)
	a.write(tokens, http.MethodPost, "/confirmations/:confirmation", "platform.mcp.confirm", a.mcpApproval)
	a.write(tokens, http.MethodPost, "", oplog.ActionMCPTokenIssue, a.issueMCPToken)
	a.write(tokens, http.MethodPut, "/:id", "platform.mcp-token.update", a.updateMCPToken)
	a.write(tokens, http.MethodPost, "/:id/revoke", oplog.ActionMCPTokenRevoke, a.revokeMCPToken)
}

func (a *API) listMCPTokens(c *gin.Context) {
	items, err := a.d.MCPTokens.ListTokens(c.Request.Context())
	if err != nil {
		mcpTokenError(c, err)
		return
	}
	httpx.OK(c, gin.H{"items": items, "permission_options": mcp.PlatformPermissions()})
}

func (a *API) issueMCPToken(c *gin.Context) {
	var in mcp.TokenInput
	if c.ShouldBindJSON(&in) != nil {
		mcpTokenError(c, mcp.ErrTokenInput)
		return
	}
	item, err := a.d.MCPTokens.IssueToken(c.Request.Context(), adminsession.UserID(c), in)
	if err != nil {
		mcpTokenError(c, err)
		return
	}
	oplog.SetDetail(c, map[string]any{"token_id": item.ID, "permissions": item.Permissions})
	httpx.Created(c, item)
}

func (a *API) revokeMCPToken(c *gin.Context) {
	var in struct {
		Version int64 `json:"ver"`
	}
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 || c.ShouldBindJSON(&in) != nil || in.Version <= 0 {
		mcpTokenError(c, mcp.ErrTokenInput)
		return
	}
	item, err := a.d.MCPTokens.RevokeToken(c.Request.Context(), id, in.Version)
	if err != nil {
		mcpTokenError(c, err)
		return
	}
	oplog.SetDetail(c, map[string]any{"token_id": item.ID})
	httpx.OK(c, item)
}

func mcpTokenError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, mcp.ErrTokenInput):
		httpx.ErrorL(c, http.StatusBadRequest, mcp.ErrTokenInput.Error())
	case errors.Is(err, mcp.ErrTokenNotFound):
		httpx.ErrorS(c, httpx.SubNotFound, mcp.ErrTokenNotFound.Error())
	case errors.Is(err, mcp.ErrTokenChanged):
		httpx.ErrorS(c, httpx.SubMCPTokenChanged, mcp.ErrTokenChanged.Error())
	case errors.Is(err, mcp.ErrUnauthenticated):
		httpx.ErrorS(c, httpx.SubForbidden, "无权签发 MCP 令牌")
	default:
		httpx.Fail(c, http.StatusInternalServerError, "MCP 令牌管理操作失败", err)
	}
}

func (a *API) updateMCPToken(c *gin.Context) {
	var in struct {
		Version     int64    `json:"ver"`
		Permissions []string `json:"permissions"`
	}
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 || c.ShouldBindJSON(&in) != nil || in.Version <= 0 || in.Permissions == nil {
		mcpTokenError(c, mcp.ErrTokenInput)
		return
	}
	item, err := a.d.MCPTokens.UpdateToken(c.Request.Context(), id, in.Version, in.Permissions)
	if err != nil {
		mcpTokenError(c, err)
		return
	}
	oplog.SetDetail(c, map[string]any{"token_id": item.ID, "permissions": item.Permissions})
	httpx.OK(c, item)
}
