package adminapi

import (
	"cmp"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/upstreamerr"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func canImportDraft(p mpdev.TemplateProject, tid int64, source string) bool {
	return source != "" && p.VisibleTo(tid) && slices.Contains(p.SourceAppIDs, source)
}

// 草稿和入库使用平台令牌，不能等提交时才发现目标账号不是小程序。
func (h TenantAuthorizers) draftTarget(c *gin.Context) (MPDevService, string, bool) {
	svc, appID, ok := h.api.mpService(c)
	if !ok {
		return nil, "", false
	}
	p, err := h.api.d.Registry.AuthorizerRepo().GetProfile(c.Request.Context(), appID)
	switch {
	case errors.Is(err, authorizer.ErrNotFound):
		httpx.ErrorS(c, httpx.SubNotFound, "授权方不存在")
	case err != nil:
		httpx.Fail(c, http.StatusInternalServerError, "读取目标小程序失败", err)
	case p.AuthStatus != authorizer.AuthStatusAuthorized:
		httpx.ErrorS(c, httpx.SubNeedReauth, "目标小程序授权已失效，请重新授权")
	case p.AccountType != 2:
		upstreamerr.MPFail(c, mpdev.ErrNotMiniProgram)
	default:
		return svc, appID, true
	}
	return nil, "", false
}

func (h TenantAuthorizers) TemplateDrafts(c *gin.Context, tid int64) {
	svc, _, ok := h.draftTarget(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	projects, err := h.api.d.TemplatePolicies.List(ctx)
	if err != nil {
		templateProjectError(c, err)
		return
	}
	bySource := make(map[string][]gin.H)
	for _, p := range projects {
		if !p.VisibleTo(tid) {
			continue
		}
		option := gin.H{
			"project_id": strconv.FormatInt(p.ID, 10), "name": p.Name,
			"visibility": p.Visibility, "shared": p.Visibility == mpdev.TemplateCommon || len(p.Tenants) > 1,
		}
		for _, source := range p.SourceAppIDs {
			bySource[source] = append(bySource[source], option)
		}
	}
	items := []gin.H{}
	if len(bySource) > 0 {
		drafts, err := svc.Drafts(ctx)
		if err != nil {
			upstreamerr.MPFail(c, err)
			return
		}
		slices.SortStableFunc(drafts, func(a, b wxopen.TemplateDraft) int { return cmp.Compare(b.CreateTime, a.CreateTime) })
		for _, d := range drafts {
			options := bySource[d.SourceMiniprogramAppID]
			if d.SourceMiniprogramAppID == "" || len(options) == 0 {
				continue
			}
			items = append(items, gin.H{
				"draft_id": strconv.FormatInt(d.DraftID, 10), "create_time": d.CreateTime,
				"user_version": d.UserVersion, "user_desc": d.UserDesc,
				"source_miniprogram": d.SourceMiniprogram, "source_miniprogram_appid": d.SourceMiniprogramAppID,
				"projects": options,
			})
		}
	}
	httpx.OK(c, gin.H{"items": items})
}

type workspaceCommit struct {
	UserVersion string `json:"user_version"`
	UserDesc    string `json:"user_desc"`
	ExtJSON     string `json:"ext_json"`
}

func (req *workspaceCommit) prepare(c *gin.Context, appID string) bool {
	req.UserVersion = strings.TrimSpace(req.UserVersion)
	if utf8.RuneCountInString(req.UserVersion) > 64 {
		httpx.ErrorL(c, http.StatusBadRequest, "版本号不能超过 64 个字符")
		return false
	}
	if utf8.RuneCountInString(req.UserDesc) > 512 {
		httpx.ErrorL(c, http.StatusBadRequest, "版本说明不能超过 512 个字符")
		return false
	}
	ext := map[string]json.RawMessage{}
	if req.ExtJSON != "" && (json.Unmarshal([]byte(req.ExtJSON), &ext) != nil || ext == nil) {
		httpx.ErrorL(c, http.StatusBadRequest, "扩展配置必须是 JSON 对象")
		return false
	}
	ext["extAppid"] = json.RawMessage(strconv.Quote(appID))
	encoded, err := json.Marshal(ext)
	if err != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "扩展配置无效")
		return false
	}
	if len(encoded) > 65535 {
		httpx.ErrorL(c, http.StatusBadRequest, "扩展配置含目标 AppID 不能超过 65535 字节")
		return false
	}
	req.ExtJSON = string(encoded)
	return true
}

// ImportAndCommit 只用已确认归属的普通模板提交，微信入库成功后不回滚模板。
func (h TenantAuthorizers) ImportAndCommit(c *gin.Context, tid int64, scope *mpdev.DraftScope, recheck func(*gin.Context) bool) {
	svc, appID, ok := h.draftTarget(c)
	if !ok {
		return
	}
	var req struct {
		templateDraftInput
		workspaceCommit
	}
	if c.ShouldBindJSON(&req) != nil || strings.TrimSpace(req.UserVersion) == "" {
		httpx.ErrorL(c, http.StatusBadRequest, "请填写有效版本号和草稿信息")
		return
	}
	if !req.prepare(c, appID) {
		return
	}
	req.scope = scope
	item, _ := h.api.importTemplate(c, req.templateDraftInput, 0, &tid)
	if item == nil {
		return
	}
	detail := map[string]any{"draft_id": req.DraftID, "project_id": req.ProjectID, "import_id": strconv.FormatInt(item.ID, 10)}
	oplog.SetDetail(c, detail)
	if item.TemplateID == nil {
		detail["status"] = "pending"
		oplog.SetFailure(c, http.StatusConflict*100)
		httpx.OK(c, gin.H{"status": "pending", "message": "入库结果或模板归属待确认，未提交体验版。请在管理端核对后从代码模板提交。"})
		return
	}
	if !recheck(c) {
		return
	}
	id := *item.TemplateID
	ctx := c.Request.Context()
	bindings, err := h.api.d.TemplatePolicies.TemplateProjects(ctx, []int64{id})
	if err != nil {
		templateProjectError(c, err)
		return
	}
	project := bindings[id]
	if scope != nil && !scope.Matches(project, item.SourceAppID) {
		httpx.ErrorL(c, http.StatusConflict, "模板项目共享范围已变化，未提交体验版")
		return
	}
	if project.ID != item.ProjectID || !canImportDraft(project, tid, item.SourceAppID) {
		httpx.ErrorS(c, httpx.SubNotFound, "模板归属或开发来源已变化，未提交体验版")
		return
	}
	v, err := svc.Commit(ctx, appID, mpdev.CommitInput{
		TemplateID: id, UserVersion: req.UserVersion,
		UserDesc: req.UserDesc, ExtJSON: req.ExtJSON,
	})
	status, message := "committed", "体验版已提交"
	if err != nil {
		subCode := http.StatusInternalServerError * 100
		var apiErr *wxopen.APIError
		switch {
		case errors.Is(err, mpdev.ErrCommitSave):
			status, message = "unrecorded", mpdev.ErrCommitSave.Error()
		case errors.Is(err, mpdev.ErrVersionBusy):
			subCode = http.StatusConflict * 100
			status, message = "commit_failed", mpdev.ErrVersionBusy.Error()
		case errors.Is(err, mpdev.ErrCommitNotSent):
			status, message = "commit_failed", mpdev.ErrCommitNotSent.Error()
		case errors.As(err, &apiErr):
			subCode = httpx.SubWechatAPIError
			status, message = "commit_failed", "微信拒绝提交："+strconv.Itoa(apiErr.ErrCode)+" "+apiErr.ErrMsg
		default:
			h.api.d.Logger.ErrorContext(ctx, "模板已入库，体验版提交结果待核实", "appid", appID, "template_id", id, "err", err)
			status, message = "unknown", "提交结果待核实，请先核对体验版，勿重复提交"
		}
		oplog.SetFailure(c, subCode)
	}
	detail["template_id"] = strconv.FormatInt(id, 10)
	detail["status"] = status
	result := gin.H{"status": status, "template_id": detail["template_id"], "message": message}
	if err == nil {
		result["version_id"] = strconv.FormatInt(v.ID, 10)
		result["user_version"] = v.UserVersion
	}
	httpx.OK(c, result)
}
