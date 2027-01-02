package userapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/projectmcp"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

type mcpWorkspaceError struct {
	code    int
	message string
}

func (e mcpWorkspaceError) Error() string { return e.message }

// RunMiniApp adapts an authorized MCP invocation to the workspace handlers.
// Only the token actor is used. No cookies, browser session or HTTP round trip.
func (a *API) RunMiniApp(ctx context.Context, p projectmcp.PendingAction, requestID string) (any, error) {
	if p.Tool != "list_mp_drafts" && !projectmcp.SupportsDirectMP(p.Tool) {
		return nil, tenant.ErrForbidden
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/mcp", nil)
	if err != nil {
		return nil, err
	}
	c := &gin.Context{Request: req, Params: gin.Params{{Key: "tid", Value: strconv.FormatInt(p.Actor.TenantID, 10)}}}
	c.Set(userKey, &account.Account{ID: p.Actor.UserID})
	c.Set(httpx.RequestIDKey, requestID)
	return a.executeWorkspaceAction(c, p)
}

func (a *API) executeWorkspaceAction(c *gin.Context, p projectmcp.PendingAction) (any, error) {
	name, raw := p.Tool, p.Arguments
	var arg struct {
		AppID      string `json:"appid"`
		VersionID  string `json:"version_id"`
		AppVersion string `json:"app_version"`
		Enabled    *bool  `json:"enabled"`
	}
	if json.Unmarshal(raw, &arg) != nil || name != "invite_member" && arg.AppID == "" {
		return nil, project.ErrInput
	}
	if p.AppID != arg.AppID {
		return nil, tenant.ErrForbidden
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
	case "list_mp_drafts":
		permission = tenantperm.MPCodeCommit
		handler = func(c *gin.Context) { h.TemplateDrafts(c, tenantID(c)) }
	case "import_and_commit_mp_code":
		permission = tenantperm.MPCodeCommit
		handler = func(c *gin.Context) {
			h.ImportAndCommit(c, tenantID(c), p.DraftScope, func(c *gin.Context) bool {
				if err := a.deps.MCP.Recheck(c.Request.Context(), a.deps.Projects, p); err != nil {
					fail(c, err)
					return false
				}
				return true
			})
		}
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
	if err := a.authorizeTenantApp(c, p.Actor.TenantID, currentUser(c).ID, permission, arg.AppID); err != nil {
		return nil, err
	}
	if (name == "list_mp_drafts" || name == "import_and_commit_mp_code") && !currentMembership(c).Tenant.DeveloperMode {
		return nil, tenant.ErrForbidden
	}
	params := gin.Params{{Key: "tid", Value: c.Param("tid")}, {Key: "appid", Value: arg.AppID}, {Key: "id", Value: arg.VersionID}}
	data, err := runMCPWorkspaceHandler(c, params, raw, handler)
	if err != nil {
		if business, ok := err.(mcpWorkspaceError); ok && business.code != 403 && business.code != 404 && projectmcp.SupportsDirectMP(name) {
			return mpFailure(name, business), nil
		}
		return nil, err
	}
	if name == "list_mp_drafts" {
		return data, nil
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
	result := projectmcp.MPResult{"completed": true}
	for _, k := range []string{"id", "template_id", "version_id", "audit_id", "user_version", "stage", "auto_release", "auto_release_status", "enabled", "role", "status", "expires_at"} {
		if value, ok := data[k]; ok {
			result[k] = value
		}
	}
	if name == "import_and_commit_mp_code" && string(data["status"]) != `"committed"` {
		result["completed"] = false
		// Never echo upstream error text in a tool receipt.
		if string(data["status"]) == `"commit_failed"` {
			result["message"] = "模板已入库，体验版提交失败。可核对后用模板编号重试。"
		}
	}
	if name == "commit_mp_code" {
		result["status"] = "committed"
	}
	if data["id"] != nil && (name == "commit_mp_code" || name == "submit_mp_audit" || name == "set_mp_auto_release") {
		result["version_id"] = data["id"]
	}
	if !projectmcp.SupportsDirectMP(name) {
		return gin.H(result), nil
	}
	return result, nil
}

func mpFailure(name string, err mcpWorkspaceError) projectmcp.MPResult {
	status, message := "failed", "操作失败，请核对参数和权限"
	switch {
	case err.message == mpdev.ErrCommitSave.Error():
		status, message = "unrecorded", mpdev.ErrCommitSave.Error()
	case err.code >= 500:
		status, message = "unknown", "操作结果待核实，请勿重复提交"
	case err.code == 409:
		status, message = "conflict", err.message
	case name == "commit_mp_code":
		status, message = "commit_failed", "体验版提交失败，请核对模板和版本信息"
	}
	return projectmcp.MPResult{"completed": false, "status": status, "message": message}
}

type mcpWorkspaceWriter struct {
	gin.ResponseWriter
	body   bytes.Buffer
	header http.Header
}

func (w *mcpWorkspaceWriter) Header() http.Header         { return w.header }
func (w *mcpWorkspaceWriter) WriteHeader(int)             {}
func (w *mcpWorkspaceWriter) Write(p []byte) (int, error) { return w.body.Write(p) }

// 复用工作台 JSON 处理器，不重新路由，也不让内层响应覆盖确认请求的审计信息。
func runMCPWorkspaceHandler(c *gin.Context, params gin.Params, raw json.RawMessage, handler gin.HandlerFunc) (map[string]json.RawMessage, error) {
	req := c.Request.Clone(c.Request.Context())
	req.Body = io.NopCloser(bytes.NewReader(raw))
	req.ContentLength = int64(len(raw))
	req.Header.Set("Content-Type", "application/json")
	writer := &mcpWorkspaceWriter{header: make(http.Header)}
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
