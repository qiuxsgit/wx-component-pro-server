package userapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/projectmcp"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
)

func approvalDecision(c *gin.Context) string {
	if c.GetHeader("X-Workspace-Request") != "1" || c.ContentType() != "application/json" {
		return ""
	}
	var v struct {
		Decision string `json:"decision"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 256))
	dec.DisallowUnknownFields()
	if dec.Decode(&v) != nil || dec.Decode(new(any)) != io.EOF || v.Decision != "approve" && v.Decision != "cancel" {
		return ""
	}
	return v.Decision
}

func (a *API) mcpConfirmation(c *gin.Context) {
	key := c.Param("ticket")
	post := c.Request.Method == http.MethodPost
	var decision string
	if post {
		decision = approvalDecision(c)
		if decision == "" {
			httpx.ErrorL(c, 400, "请在工作台核对并确认操作")
			return
		}
	}
	svc := a.deps.MCP
	if len(key) != 26 || svc.Cache == nil || a.deps.Projects == nil {
		httpx.ErrorL(c, 404, "确认请求不存在")
		return
	}
	ctx := c.Request.Context()
	p, err := svc.Pending(ctx, a.deps.Projects, projectActor(c), key, post)
	if err != nil {
		httpx.ErrorL(c, 403, "确认请求已失效或当前账号无权处理，请重新发起")
		return
	}
	if !post {
		httpx.OK(c, p.Preview())
		return
	}
	tid := tenantID(c)
	oplog.SetTarget(c, oplog.Target{TenantID: &tid, AppID: p.AppID})
	audit := gin.H{"source": "mcp", "tool": p.Tool, "token_id": strconv.FormatInt(p.TokenID, 10), "decision": decision}
	oplog.SetDetail(c, audit)
	if decision == "cancel" {
		if err := svc.Record(ctx, key, p, "cancelled", nil); err != nil {
			fail(c, err)
			return
		}
		httpx.OK(c, gin.H{"result": gin.H{"state": "cancelled"}})
		return
	}
	if err := svc.Record(ctx, key, p, "running", nil); err != nil {
		fail(c, err)
		return
	}
	var result any
	switch p.Tool {
	case "run_writing_assistant":
		result, err = a.runMCPWriting(ctx, p)
	case "refresh_authorizer_profile", "update_dispatch_config", "commit_mp_code", "import_and_commit_mp_code", "submit_mp_audit", "set_mp_auto_release", "release_mp_version", "revert_mp_version", "invite_member":
		if p.Tool == "import_and_commit_mp_code" && p.DraftScope == nil {
			err = tenant.ErrForbidden
			break
		}
		result, err = a.executeWorkspaceAction(c, p)
	default:
		result, err = svc.ExecuteConfirmed(ctx, a.deps.Projects, p, c.GetString(httpx.RequestIDKey))
	}
	if change, ok := result.(projectmcp.KeyChangeResult); ok && err == nil {
		audit["change"] = change.AuditDetail
	}
	state := "completed"
	if _, ok := result.(projectmcp.MPResult); ok {
		audit["mode"] = "confirmed"
		if projectmcp.RecordMP(audit, p.Arguments, result) {
			state = "failed"
			oplog.SetFailure(c, 40900)
		}
	}
	oplog.SetDetail(c, audit)
	if err != nil {
		if e := svc.Record(ctx, key, p, "failed", nil); e != nil {
			a.deps.Logger.Error("MCP 失败回执保存失败", "tool", p.Tool)
		}
		var business mcpWorkspaceError
		switch {
		case errors.Is(err, tenant.ErrKeyConflict), errors.Is(err, tenant.ErrKeyPolicyConflict):
			httpx.ErrorL(c, 409, tenant.ErrKeyPolicyConflict.Error())
		case errors.Is(err, tenant.ErrKeyAccount), errors.Is(err, tenant.ErrNotFound):
			httpx.ErrorL(c, 403, "确认请求已失效或当前账号无权处理，请重新发起")
		case errors.As(err, &business):
			httpx.ErrorL(c, business.code, business.message)
		case errors.Is(err, tenant.ErrForbidden), errors.Is(err, project.ErrConflict), errors.Is(err, project.ErrInput):
			projectResult(c, nil, err)
		default:
			httpx.ErrorL(c, 502, "操作未确认成功，请核对业务记录后再决定是否重试")
		}
		return
	}
	out := gin.H{"result": result}
	if err := svc.Record(ctx, key, p, state, result); err != nil {
		out["warning"] = "操作已执行，结果未能同步给 MCP，请勿重复操作"
	}
	if secret := c.GetString("mcp.dispatch_secret"); secret != "" {
		out["dispatch_secret"] = secret
	}
	httpx.OK(c, out)
}
