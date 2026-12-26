package adminapi

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/upstreamerr"
)

type projectScopeInput struct {
	SourceAppIDs []string `json:"source_appids"`
	Name         string   `json:"name"`
	Visibility   int      `json:"visibility"`
	TenantIDs    []string `json:"tenant_ids"`
}

func projectID(c *gin.Context, raw string) (int64, bool) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		httpx.ErrorL(c, http.StatusBadRequest, "project_id 须为正整数字符串")
		return 0, false
	}
	return id, true
}

func validTemplateType(c *gin.Context, templateType *int) bool {
	if templateType == nil || (*templateType != 0 && *templateType != 1) {
		httpx.ErrorL(c, http.StatusBadRequest, "template_type 须为 0（普通）或 1（标准）")
		return false
	}
	return true
}

func projectScope(c *gin.Context, body projectScopeInput) ([]int64, bool) {
	if body.Visibility != mpdev.TemplateCommon && body.Visibility != mpdev.TemplatePrivate {
		httpx.ErrorL(c, http.StatusBadRequest, mpdev.ErrInvalidVisibility.Error())
		return nil, false
	}
	if body.Visibility == mpdev.TemplateCommon {
		return nil, true
	}
	ids := make([]int64, 0, len(body.TenantIDs))
	for _, raw := range body.TenantIDs {
		id, ok := parseTenantID(c, raw)
		if !ok {
			return nil, false
		}
		ids = append(ids, *id)
	}
	return ids, true
}

func templateProjectError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		httpx.ErrorS(c, httpx.SubNotFound, "模板项目或入库记录不存在")
	case errors.Is(err, mpdev.ErrInvalidVisibility), errors.Is(err, mpdev.ErrInvalidTemplateTenant), errors.Is(err, mpdev.ErrInvalidProjectName), errors.Is(err, mpdev.ErrInvalidSourceAppID):
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
	case errors.Is(err, mpdev.ErrProjectNameTaken), errors.Is(err, mpdev.ErrTemplateImportConflict):
		httpx.ErrorL(c, http.StatusConflict, err.Error())
	default:
		httpx.Fail(c, http.StatusInternalServerError, "处理模板项目失败", err)
	}
}

func (a *API) platformTemplateProjects(c *gin.Context) {
	items, err := a.d.TemplatePolicies.List(c.Request.Context())
	if err != nil {
		templateProjectError(c, err)
		return
	}
	httpx.OK(c, gin.H{"items": items})
}

func (a *API) platformCreateTemplateProject(c *gin.Context) {
	var body projectScopeInput
	if c.ShouldBindJSON(&body) != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "请求体格式错误")
		return
	}
	if body.Visibility == 0 {
		body.Visibility = mpdev.TemplatePrivate
	}
	ids, ok := projectScope(c, body)
	if !ok {
		return
	}
	project, err := a.d.TemplatePolicies.Create(c.Request.Context(), body.Name, body.Visibility, ids, body.SourceAppIDs)
	if err != nil {
		templateProjectError(c, err)
		return
	}
	oplog.SetDetail(c, map[string]any{"project_id": strconv.FormatInt(project.ID, 10), "visibility": body.Visibility, "source_appids": project.SourceAppIDs})
	httpx.OK(c, project)
}

func (a *API) platformSaveTemplateProjectScope(c *gin.Context) {
	id, ok := projectID(c, c.Param("id"))
	if !ok {
		return
	}
	var body projectScopeInput
	if c.ShouldBindJSON(&body) != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "请求体格式错误")
		return
	}
	ids, ok := projectScope(c, body)
	if !ok {
		return
	}
	detail := map[string]any{"project_id": strconv.FormatInt(id, 10), "visibility": body.Visibility}
	oplog.SetDetail(c, detail)
	project, err := a.d.TemplatePolicies.SaveScope(c.Request.Context(), id, body.Visibility, ids, body.SourceAppIDs)
	if err != nil {
		templateProjectError(c, err)
		return
	}
	detail["source_appids"] = project.SourceAppIDs
	httpx.OK(c, project)
}

func (a *API) platformAssignTemplateProject(c *gin.Context) {
	tid, ok := templateIDParam(c)
	if !ok {
		return
	}
	var body struct {
		ProjectID    string `json:"project_id"`
		TemplateType *int   `json:"template_type"`
	}
	if c.ShouldBindJSON(&body) != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "请求体格式错误")
		return
	}
	id, ok := projectID(c, body.ProjectID)
	if !ok || !validTemplateType(c, body.TemplateType) {
		return
	}
	ctx := c.Request.Context()
	svc, err := a.d.Registry.MPDev(ctx)
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	list, err := svc.Templates(ctx, *body.TemplateType)
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	for _, template := range list {
		if template.TemplateID != tid {
			continue
		}
		oplog.SetDetail(c, map[string]any{"project_id": body.ProjectID, "template_id": c.Param("id")})
		if err := a.d.TemplatePolicies.Assign(ctx, tid, id); err != nil {
			templateProjectError(c, err)
			return
		}
		if err := a.d.TemplatePolicies.CompleteAssignedImport(ctx, list, tid, *body.TemplateType); err != nil {
			a.d.Logger.WarnContext(ctx, "补齐待确认入库记录失败", "template_id", tid, "err", err)
		}
		httpx.NoData(c)
		return
	}
	httpx.ErrorS(c, httpx.SubNotFound, "模板不存在")
}
