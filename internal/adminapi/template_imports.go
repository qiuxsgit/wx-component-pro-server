package adminapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/upstreamerr"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type templateImportResult struct {
	mpdev.TemplateImport
	Status     string                 `json:"status"`
	Project    *mpdev.TemplateProject `json:"project,omitempty"`
	Candidates []gin.H                `json:"candidates,omitempty"`
	CanClose   bool                   `json:"can_close"`
}

func (a *API) importResult(ctx context.Context, item mpdev.TemplateImport, candidates []wxopen.Template, canClose bool) templateImportResult {
	result := templateImportResult{TemplateImport: item, Status: "pending", CanClose: canClose}
	if item.TemplateID != nil {
		result.Status = "bound"
		projects, err := a.d.TemplatePolicies.TemplateProjects(ctx, []int64{*item.TemplateID})
		if project, ok := projects[*item.TemplateID]; err == nil && ok {
			result.Project = &project
		}
	}
	if result.Project == nil {
		if project, err := a.d.TemplatePolicies.Project(ctx, item.ProjectID); err == nil {
			result.Project = &project
		}
	}
	for _, candidate := range candidates {
		result.Candidates = append(result.Candidates, templateJSON(candidate))
	}
	return result
}

type templateDraftInput struct {
	scope          *mpdev.DraftScope
	DraftID        string `json:"draft_id"`
	DraftCreatedAt *int64 `json:"draft_created_at"`
	ProjectID      string `json:"project_id"`
}

func (a *API) platformAddTemplate(c *gin.Context) {
	var req struct {
		templateDraftInput
		TemplateType *int `json:"template_type"`
	}
	if c.ShouldBindJSON(&req) != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "请求体格式错误")
		return
	}
	if !validTemplateType(c, req.TemplateType) {
		return
	}
	item, candidates := a.importTemplate(c, req.templateDraftInput, *req.TemplateType, nil)
	if item != nil {
		httpx.OK(c, a.importResult(c.Request.Context(), *item, candidates, false))
	}
}

// importTemplate 共用微信入库与归属确认。管理端不传租户，工作台必须用微信来源或原入库记录核对项目。
func (a *API) importTemplate(c *gin.Context, req templateDraftInput, kind int, tenantID *int64) (*mpdev.TemplateImport, []wxopen.Template) {
	draftID, err := strconv.ParseInt(req.DraftID, 10, 64)
	if err != nil || draftID < 0 {
		httpx.ErrorL(c, http.StatusBadRequest, "draft_id 必填且须为非负整数")
		return nil, nil
	}
	if req.DraftCreatedAt == nil {
		httpx.ErrorL(c, http.StatusBadRequest, "draft_created_at 必填")
		return nil, nil
	}
	pid, ok := projectID(c, req.ProjectID)
	if !ok {
		return nil, nil
	}

	ctx := c.Request.Context()
	store := a.d.TemplatePolicies
	oplog.SetDetail(c, map[string]any{"draft_id": req.DraftID, "template_type": kind, "project_id": req.ProjectID})
	project, err := store.Project(ctx, pid)
	if err != nil {
		templateProjectError(c, err)
		return nil, nil
	}
	allowed := func(source string) bool {
		if req.scope != nil && !req.scope.Matches(project, source) {
			httpx.ErrorL(c, http.StatusConflict, "草稿来源或项目共享范围已变化，请重新发起")
			return false
		}
		if tenantID != nil && !canImportDraft(project, *tenantID, source) {
			httpx.ErrorS(c, httpx.SubNotFound, "草稿或模板项目不可用")
			return false
		}
		return true
	}
	existing := func(item mpdev.TemplateImport) (*mpdev.TemplateImport, []wxopen.Template) {
		if !allowed(item.SourceAppID) {
			return nil, nil
		}
		if item.ProjectID != pid {
			templateProjectError(c, mpdev.ErrTemplateImportConflict)
			return nil, nil
		}
		return &item, nil
	}
	item, err := store.FindImport(ctx, draftID, *req.DraftCreatedAt, kind)
	if err == nil {
		return existing(item)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		templateProjectError(c, err)
		return nil, nil
	}
	svc, err := a.d.Registry.MPDev(ctx)
	if err != nil {
		upstreamerr.MPFail(c, err)
		return nil, nil
	}
	drafts, err := svc.Drafts(ctx)
	if err != nil {
		upstreamerr.MPFail(c, err)
		return nil, nil
	}
	var draft *wxopen.TemplateDraft
	for i := range drafts {
		if drafts[i].DraftID == draftID && drafts[i].CreateTime == *req.DraftCreatedAt {
			draft = &drafts[i]
			break
		}
	}
	if draft == nil {
		// A concurrent caller may already have promoted this draft.
		if item, err := store.FindImport(ctx, draftID, *req.DraftCreatedAt, kind); err == nil {
			return existing(item)
		}
		httpx.ErrorS(c, httpx.SubNotFound, "草稿已变更或不存在，请刷新草稿箱")
		return nil, nil
	}
	if !allowed(draft.SourceMiniprogramAppID) {
		return nil, nil
	}
	before, err := svc.Templates(ctx, kind)
	if err != nil {
		upstreamerr.MPFail(c, err)
		return nil, nil
	}
	if tenantID != nil {
		if req.scope == nil {
			req.scope = mpdev.NewDraftScope(project, draft.SourceMiniprogramAppID)
		}
		project, err = store.Project(ctx, pid)
		if err != nil {
			templateProjectError(c, err)
			return nil, nil
		}
		if !allowed(draft.SourceMiniprogramAppID) {
			return nil, nil
		}
	}
	item, created, err := store.BeginImport(ctx, mpdev.TemplateImport{
		DraftID: draftID, DraftCreatedAt: draft.CreateTime, TemplateType: kind, ProjectID: pid,
		Version: draft.UserVersion, SourceAppID: draft.SourceMiniprogramAppID, Baseline: templateIDs(before),
	})
	if err != nil {
		templateProjectError(c, err)
		return nil, nil
	}
	if !created {
		return existing(item)
	}

	writeCtx, cancel := context.WithDeadline(context.WithoutCancel(ctx), item.CreatedAt.Add(mpdev.TemplateImportTimeout))
	defer cancel()
	addErr := svc.AddTemplate(writeCtx, draftID, kind)
	finalCtx, finish := context.WithTimeout(context.WithoutCancel(ctx), mpdev.TemplateImportFinalizeTimeout)
	defer finish()
	if addErr != nil {
		var apiErr *wxopen.APIError
		if errors.As(addErr, &apiErr) || errors.Is(addErr, mpdev.ErrTemplateAddNotSent) {
			if cleanupErr := store.DiscardUnconfirmedImport(finalCtx, item.ID); cleanupErr != nil {
				a.d.Logger.ErrorContext(writeCtx, "清理微信入库失败记录", "import_id", item.ID, "err", cleanupErr)
			}
			upstreamerr.MPFail(c, addErr)
			return nil, nil
		}
		a.d.Logger.WarnContext(writeCtx, "微信入库结果待核对", "import_id", item.ID, "err", addErr)
		return &item, nil
	}
	item.WechatConfirmed = true
	if err := store.ConfirmWechatImport(finalCtx, item.ID); err != nil {
		a.d.Logger.ErrorContext(writeCtx, "保存微信入库结果失败", "import_id", item.ID, "err", err)
	}
	resolved, candidates, _, err := a.resolveTemplateImport(writeCtx, svc, item, nil, req.scope)
	if err != nil {
		a.d.Logger.WarnContext(writeCtx, "微信已入库，模板归属待确认", "import_id", item.ID, "err", err)
	}
	return &resolved, candidates
}

func (a *API) platformTemplateImports(c *gin.Context) {
	ctx := c.Request.Context()
	items, err := a.d.TemplatePolicies.PendingImports(ctx)
	if err != nil {
		templateProjectError(c, err)
		return
	}
	results := make([]templateImportResult, 0, len(items))
	for _, item := range items {
		results = append(results, a.importResult(ctx, item, nil, false))
	}
	httpx.OK(c, gin.H{"items": results})
}

func (a *API) readTemplateImport(c *gin.Context) (mpdev.TemplateImport, MPDevService, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		httpx.ErrorL(c, http.StatusBadRequest, "import_id 须为正整数")
		return mpdev.TemplateImport{}, nil, false
	}
	ctx := c.Request.Context()
	item, err := a.d.TemplatePolicies.Import(ctx, id)
	if err != nil {
		templateProjectError(c, err)
		return item, nil, false
	}
	if item.TemplateID != nil {
		httpx.OK(c, a.importResult(ctx, item, nil, false))
		return item, nil, false
	}
	svc, err := a.d.Registry.MPDev(ctx)
	if err != nil {
		upstreamerr.MPFail(c, err)
		return item, nil, false
	}
	oplog.SetDetail(c, map[string]any{"import_id": c.Param("id"), "project_id": strconv.FormatInt(item.ProjectID, 10)})
	return item, svc, true
}

func (a *API) resolveTemplateImport(ctx context.Context, svc MPDevService, item mpdev.TemplateImport, selected *int64, scope *mpdev.DraftScope) (mpdev.TemplateImport, []wxopen.Template, bool, error) {
	list, err := svc.Templates(ctx, item.TemplateType)
	if err != nil {
		return item, nil, false, err
	}
	exact, candidates, possible := item.Candidates(list)
	var tid *int64
	if selected != nil {
		for _, candidate := range append(exact, candidates...) {
			if candidate.TemplateID == *selected {
				tid = selected
				break
			}
		}
		if tid == nil {
			return item, candidates, possible, mpdev.ErrTemplateImportConflict
		}
	} else if len(exact) == 1 {
		tid = &exact[0].TemplateID
	}
	if tid == nil {
		if len(exact) > 0 {
			candidates = exact
		}
		return item, candidates, possible, nil
	}
	resolved, err := a.d.TemplatePolicies.BindImport(ctx, item.ID, *tid, scope)
	if err != nil {
		return item, candidates, possible, err
	}
	return resolved, nil, false, nil
}

func (a *API) platformResolveTemplateImport(c *gin.Context) {
	item, svc, ok := a.readTemplateImport(c)
	if !ok {
		return
	}
	var body struct {
		TemplateID *string `json:"template_id"`
	}
	if c.ShouldBindJSON(&body) != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "请求体格式错误")
		return
	}
	var selected *int64
	if body.TemplateID != nil {
		tid, err := strconv.ParseInt(*body.TemplateID, 10, 64)
		if err != nil || tid < 0 {
			httpx.ErrorL(c, http.StatusBadRequest, "template_id 须为非负整数字符串")
			return
		}
		selected = &tid
		oplog.SetDetail(c, map[string]any{"import_id": c.Param("id"), "project_id": strconv.FormatInt(item.ProjectID, 10), "template_id": *body.TemplateID})
	}
	ctx := c.Request.Context()
	resolved, candidates, possible, err := a.resolveTemplateImport(ctx, svc, item, selected, nil)
	if err != nil {
		if errors.Is(err, mpdev.ErrTemplateImportConflict) {
			templateProjectError(c, err)
		} else {
			upstreamerr.MPFail(c, err)
		}
		return
	}
	canClose := !item.WechatConfirmed && !possible && !time.Now().Before(item.RetryAfter())
	httpx.OK(c, a.importResult(ctx, resolved, candidates, canClose))
}

func (a *API) platformCloseTemplateImport(c *gin.Context) {
	item, svc, ok := a.readTemplateImport(c)
	if !ok {
		return
	}
	if item.WechatConfirmed || time.Now().Before(item.RetryAfter()) {
		templateProjectError(c, mpdev.ErrTemplateImportConflict)
		return
	}
	ctx := c.Request.Context()
	resolved, candidates, possible, err := a.resolveTemplateImport(ctx, svc, item, nil, nil)
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	if resolved.TemplateID != nil || possible {
		httpx.OK(c, a.importResult(ctx, resolved, candidates, false))
		return
	}
	if err := a.d.TemplatePolicies.DiscardUnconfirmedImport(ctx, item.ID); err != nil {
		templateProjectError(c, err)
		return
	}
	httpx.NoData(c)
}

// pendingTemplateDelete protects the only WeChat evidence for a pending import.
// Once association is confirmed the normal delete can also clear its import row.
func (a *API) pendingTemplateDelete(ctx context.Context, svc MPDevService, templateID int64) (bool, error) {
	items, err := a.d.TemplatePolicies.PendingImports(ctx)
	if err != nil {
		return false, err
	}
	byType := make(map[int][]wxopen.Template)
	for _, item := range items {
		list, loaded := byType[item.TemplateType]
		if !loaded {
			list, err = svc.Templates(ctx, item.TemplateType)
			if err != nil {
				return false, err
			}
			byType[item.TemplateType] = list
		}
		for _, template := range list {
			if template.TemplateID == templateID {
				_, _, possible := item.Candidates([]wxopen.Template{template})
				if possible {
					return true, nil
				}
			}
		}
	}
	return false, nil
}
