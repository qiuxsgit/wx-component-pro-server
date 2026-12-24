package userapi

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

type mcpWorkspaceError struct {
	code    int
	message string
}

func (e mcpWorkspaceError) Error() string { return e.message }

// 只接收已确认的工具名和原始参数。工作空间与操作人始终来自登录请求。
func (a *API) executeMCPWorkspace(c *gin.Context, name string, raw json.RawMessage) (any, error) {
	var arg struct {
		AppID      string `json:"appid"`
		VersionID  string `json:"version_id"`
		AppVersion string `json:"app_version"`
		Enabled    *bool  `json:"enabled"`
	}
	if json.Unmarshal(raw, &arg) != nil || name != "invite_member" && arg.AppID == "" {
		return nil, project.ErrInput
	}
	h := a.deps.Authorizers.WithWriteChecks(func(ctx *gin.Context) bool {
		if err := a.checkOwnership(ctx.Request.Context(), arg.AppID, tenantID(ctx)); err != nil {
			fail(ctx, err)
			return false
		}
		return true
	}, func(ctx *gin.Context) bool {
		if err := a.authorize(ctx, tenantperm.MPRelease, true); err != nil {
			fail(ctx, err)
			return false
		}
		return true
	})
	var permission tenantperm.Key
	var handler gin.HandlerFunc
	var target string
	switch name {
	case "invite_member":
		permission, handler = tenantperm.MemberManage, a.invite
	case "refresh_authorizer_profile":
		permission, handler = tenantperm.AuthorizerAuthorize, a.syncAuthorizerProfile
	case "commit_mp_code":
		permission, handler = tenantperm.MPCodeCommit, h.CommitIfVisible(a.templateVisible)
	case "update_dispatch_config":
		if arg.Enabled == nil {
			return nil, project.ErrInput
		}
		target = "PUT /endpoint"
	case "submit_mp_audit":
		if _, ok := positiveID(arg.VersionID); !ok {
			return nil, project.ErrInput
		}
		target = "POST /audit"
	case "set_mp_auto_release":
		target = "PUT /versions/:id/auto-release"
	case "release_mp_version":
		target = "POST /release"
	case "revert_mp_version":
		if strings.TrimSpace(arg.AppVersion) == "" {
			return nil, project.ErrInput
		}
		target = "POST /revert"
	default:
		return nil, tenant.ErrForbidden
	}
	if target != "" {
		for _, r := range h.Routes(PermMember, tenantID) {
			if r.Method+" "+r.Path == target {
				permission, handler = r.Permission, r.Handler
				break
			}
		}
	}
	if handler == nil {
		return nil, tenant.ErrForbidden
	}
	if err := a.authorizeTenantApp(c, tenantID(c), currentUser(c).ID, permission, arg.AppID); err != nil {
		return nil, err
	}
	params := gin.Params{{Key: "tid", Value: c.Param("tid")}, {Key: "appid", Value: arg.AppID}, {Key: "id", Value: arg.VersionID}}
	data, err := runMCPWorkspaceHandler(c, params, raw, handler)
	if err != nil {
		return nil, err
	}
	// 首次创建的密钥仅交付给当前登录用户，不进入 MCP 操作回执。
	if name == "update_dispatch_config" && data["secret"] != nil {
		var secret string
		if err := json.Unmarshal(data["secret"], &secret); err != nil {
			return nil, err
		}
		c.Set("mcp.dispatch_secret", secret)
	}
	// 仅交付必要的操作回执。不转发密钥、扩展配置、手机号或微信原始响应。
	result := gin.H{"completed": true}
	for _, k := range []string{"id", "audit_id", "user_version", "stage", "auto_release", "auto_release_status", "enabled", "role", "status", "expires_at"} {
		if value, ok := data[k]; ok {
			result[k] = value
		}
	}
	return result, nil
}

type mcpWorkspaceWriter struct {
	gin.ResponseWriter
	body bytes.Buffer
}

func (w *mcpWorkspaceWriter) Write(p []byte) (int, error) { return w.body.Write(p) }

// 复用工作台 JSON 处理器，不重新路由，也不让内层响应覆盖确认请求的审计信息。
func runMCPWorkspaceHandler(c *gin.Context, params gin.Params, raw json.RawMessage, handler gin.HandlerFunc) (map[string]json.RawMessage, error) {
	req := c.Request.Clone(c.Request.Context())
	req.Body = io.NopCloser(bytes.NewReader(raw))
	req.ContentLength = int64(len(raw))
	req.Header.Set("Content-Type", "application/json")
	writer := &mcpWorkspaceWriter{ResponseWriter: c.Writer}
	child := &gin.Context{Request: req, Writer: writer, Params: params}
	child.Set(userKey, currentUser(c))
	child.Set("tenant.membership", currentMembership(c))
	child.Set(httpx.RequestIDKey, httpx.RequestID(c))
	handler(child)
	var result struct {
		Code    int                        `json:"code"`
		Message string                     `json:"message"`
		Data    map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(writer.body.Bytes(), &result); err != nil {
		return nil, err
	}
	if result.Code != 200 && result.Code != 201 {
		return nil, mcpWorkspaceError{result.Code, result.Message}
	}
	return result.Data, nil
}
