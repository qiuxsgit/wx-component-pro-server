package adminapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authflow"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/reconcile"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/upstreamerr"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

// registerPlatformOps 挂平台区里"要打微信"的那几个端点。
//
// [重要] 代码模板库归**平台区**不归账号区（设计 §6）：它用 component_access_token，
// 是服务商级能力，不属于任何单个授权方。账号区的发布页只是去引用模板库里的条目。
func (a *API) registerPlatformOps(g *gin.RouterGroup) {
	a.write(g, http.MethodPost, "/platform/authorizers/claim", string(tenantperm.AuthorizerAuthorize), a.platformClaim)
	a.write(g, http.MethodPut, "/platform/templates/:id/visibility", oplog.ActionPlatformTemplateVisibility, a.platformTemplateVisibility)
	g.GET("/platform/auth-url", a.platformAuthURL)
	a.write(g, http.MethodPost, "/platform/reconcile", oplog.ActionPlatformReconcile, a.platformReconcile)
	g.GET("/platform/drafts", a.platformDrafts)
	g.GET("/platform/templates", a.platformTemplates)
	a.write(g, http.MethodPost, "/platform/templates", oplog.ActionPlatformTemplateAdd, a.platformAddTemplate)
	a.write(g, http.MethodDelete, "/platform/templates/:id", oplog.ActionPlatformTemplateDelete, a.platformDeleteTemplate)
}

// platformAuthURL 拼授权页链接。
//
// [重要] 查询参数与既有 /inner/auth-url 保持一致，且复用同一个 authflow.BuildAuthURL ——
// 不另起一套。两套拼法迟早会在 redirect_uri 编码或 #wechat_redirect 后缀上分叉，
// 而那两处正是这个链接最容易坏掉的地方。
func (a *API) platformAuthURL(c *gin.Context) {
	redirectURI := c.Query("redirect_uri")
	if redirectURI == "" {
		httpx.ErrorL(c, http.StatusBadRequest, "redirect_uri 必填")
		return
	}
	authType, err := strconv.Atoi(c.DefaultQuery("auth_type", "3"))
	if err != nil || authType < 1 || authType > 3 {
		httpx.ErrorL(c, http.StatusBadRequest, "auth_type 须为 1/2/3")
		return
	}
	// 只认小写，与 /inner 一致：大小写都放行等于给自己留一个"有时能用"的参数。
	kind := authflow.AuthURLKind(c.DefaultQuery("kind", string(authflow.KindPC)))
	if kind != authflow.KindPC && kind != authflow.KindMobile {
		httpx.ErrorL(c, http.StatusBadRequest, "kind 须为 pc 或 mobile")
		return
	}

	ctx := c.Request.Context()
	redirectURI, ok := a.platformStateRedirect(c, redirectURI)
	if !ok {
		return
	}
	preAuthCode, err := a.d.Registry.PreAuthCode(ctx)
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}

	url, err := authflow.BuildAuthURL(kind, a.d.Registry.ComponentAppID(), preAuthCode, redirectURI, authType)
	if err != nil {
		httpx.Fail(c, http.StatusInternalServerError, "拼授权链接失败", err)
		return
	}
	// [重要] pre_auth_code 本身就在这个 URL 里，它有 10 分钟有效期且只能用于换授权。
	// 不单独回传它，也不打日志——只回可直接使用的完整链接。
	httpx.OK(c, gin.H{"url": url, "kind": string(kind), "auth_type": authType})
}

// platformReconcile 与微信侧对账授权方列表。
//
// [重要] 四类标签的文案原样沿用 admin-cli sync-authorizers（设计 §10）：
// 其中 need_reauth 与 missing_profile **语义相反** —— 前者必须让商户重新授权且补不回，
// 后者凭据完好、不需要商户做任何事。前端呈现时也不许把两者混在一个列表里。
func (a *API) platformReconcile(c *gin.Context) {
	report, err := a.d.Registry.Reconcile(c.Request.Context())
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}

	norm := func(s []string) []string {
		if s == nil {
			return []string{}
		}
		return s
	}
	// 补齐是本端点的副作用，日志里必须能看出这次刷了几个、失败几个——
	// 失败是逐条记在响应里的，但日志是事后追查唯一的凭据。
	refreshed, failed, skipped := 0, 0, 0
	if b := report.Backfill; b != nil {
		refreshed, failed, skipped = len(b.Refreshed), len(b.Failed), len(b.Skipped)
	}
	a.d.Logger.Info("adminapi: 授权方对账",
		"operator", adminsession.Subject(c),
		"wx_total", report.WxTotal, "local_credential_total", report.LocalCredentialTotal,
		"wx_only", len(report.WxOnly), "local_only", len(report.LocalOnly),
		"missing_profile", len(report.MissingProfile), "both", report.Both,
		"refreshed", refreshed, "refresh_failed", failed, "refresh_skipped", skipped)

	httpx.OK(c, gin.H{
		"wx_total":               report.WxTotal,
		"local_credential_total": report.LocalCredentialTotal,
		"local_profile_total":    report.LocalProfileTotal,
		"both":                   report.Both,
		"need_reauth": gin.H{
			"label": reconcile.LabelNeedReauth,
			"items": norm(report.WxOnly),
		},
		"verify": gin.H{
			"label": reconcile.LabelVerify,
			"items": norm(report.LocalOnly),
		},
		"missing_profile": gin.H{
			"label": reconcile.LabelMissingProfile,
			"items": norm(report.MissingProfile),
		},
		"backfill": backfillPayload(report.Backfill, norm),
	})
}

// backfillPayload 把补齐结果摊成响应字段。
//
// [重要] 三类分开出参、失败逐条带原因：这是运维唯一能看到失败原因的地方
// （服务端日志里有，但对账页的使用者未必登得上机器）。原因文本来自
// wxopen.APIError（只含 errcode+errmsg）或本地库错误，补齐这条路径全程不碰凭据。
//
// report.Backfill 为 nil 表示本次是只读对账（当前管理端不会走到，留给将来可能的只读入口）。
func backfillPayload(b *reconcile.BackfillResult, norm func([]string) []string) gin.H {
	if b == nil {
		return gin.H{"performed": false, "refreshed": []string{}, "failed": []gin.H{}, "skipped": []string{}}
	}
	failed := make([]gin.H, 0, len(b.Failed))
	for _, f := range b.Failed {
		failed = append(failed, gin.H{"appid": f.AppID, "reason": f.Reason})
	}
	return gin.H{
		"performed": true,
		"refreshed": norm(b.Refreshed),
		"failed":    failed,
		"skipped":   norm(b.Skipped),
	}
}

func (a *API) platformDrafts(c *gin.Context) {
	svc, err := a.d.Registry.MPDev(c.Request.Context())
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	drafts, err := svc.Drafts(c.Request.Context())
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}

	items := make([]gin.H, 0, len(drafts))
	for _, d := range drafts {
		items = append(items, gin.H{
			"draft_id":                 strconv.FormatInt(d.DraftID, 10),
			"user_version":             d.UserVersion,
			"user_desc":                d.UserDesc,
			"create_time":              d.CreateTime,
			"developer":                d.Developer,
			"source_miniprogram":       d.SourceMiniprogram,
			"source_miniprogram_appid": d.SourceMiniprogramAppID,
		})
	}
	httpx.OK(c, gin.H{"items": items})
}

func (a *API) platformTemplates(c *gin.Context) {
	list, ok := a.templateList(c)
	if !ok {
		return
	}
	policies, ok := loadTemplatePolicies(c, list, a.d.TemplatePolicies)
	if !ok {
		return
	}
	items := make([]gin.H, 0, len(list))
	for _, t := range list {
		p := policies[t.TemplateID]
		ids := make([]string, len(p.TenantIDs))
		for i, tid := range p.TenantIDs {
			ids[i] = strconv.FormatInt(tid, 10)
		}
		item := templateJSON(t)
		item["visibility"], item["tenant_ids"] = p.Visibility, ids
		items = append(items, item)
	}
	httpx.OK(c, gin.H{"items": items})
}

type TemplatePolicies interface {
	Policies(context.Context, []int64) (map[int64]mpdev.TemplatePolicy, error)
}

func (h TenantAuthorizers) Templates(c *gin.Context, tid int64, store TemplatePolicies) {
	list, ok := h.api.templateList(c)
	if !ok {
		return
	}
	policies, ok := loadTemplatePolicies(c, list, store)
	if !ok {
		return
	}
	items := make([]gin.H, 0, len(list))
	for _, t := range list {
		if policies[t.TemplateID].VisibleTo(tid) {
			items = append(items, templateJSON(t))
		}
	}
	httpx.OK(c, gin.H{"items": items})
}

func loadTemplatePolicies(c *gin.Context, list []wxopen.Template, store TemplatePolicies) (map[int64]mpdev.TemplatePolicy, bool) {
	ids := make([]int64, 0, len(list))
	for _, t := range list {
		ids = append(ids, t.TemplateID)
	}
	policies, err := store.Policies(c.Request.Context(), ids)
	if err != nil {
		httpx.Fail(c, http.StatusInternalServerError, "查询模板可见性失败", err)
		return nil, false
	}
	return policies, true
}

func (a *API) templateList(c *gin.Context) ([]wxopen.Template, bool) {
	svc, err := a.d.Registry.MPDev(c.Request.Context())
	if err != nil {
		upstreamerr.MPFail(c, err)
		return nil, false
	}
	// -1 表示不带 template_type 参数，由微信按默认返回。
	templateType := -1
	if raw := c.Query("template_type"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 || n > 1 {
			httpx.ErrorL(c, http.StatusBadRequest, "template_type 须为 0（普通）或 1（标准）")
			return nil, false
		}
		templateType = n
	}

	list, err := svc.Templates(c.Request.Context(), templateType)
	if err != nil {
		upstreamerr.MPFail(c, err)
		return nil, false
	}
	return list, true
}

func templateJSON(t wxopen.Template) gin.H {
	return gin.H{
		"template_id":              strconv.FormatInt(t.TemplateID, 10),
		"user_version":             t.UserVersion,
		"user_desc":                t.UserDesc,
		"create_time":              t.CreateTime,
		"developer":                t.Developer,
		"template_type":            t.TemplateType,
		"audit_status":             t.AuditStatus,
		"reason":                   t.Reason,
		"source_miniprogram":       t.SourceMiniprogram,
		"source_miniprogram_appid": t.SourceMiniprogramAppID,
	}
}

func (a *API) platformAddTemplate(c *gin.Context) {
	svc, err := a.d.Registry.MPDev(c.Request.Context())
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}

	var req struct {
		DraftID      string `json:"draft_id"`
		TemplateType int    `json:"template_type"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "请求体格式错误")
		return
	}
	draftID, err := strconv.ParseInt(req.DraftID, 10, 64)
	if err != nil || draftID < 0 {
		httpx.ErrorL(c, http.StatusBadRequest, "draft_id 必填且须为非负整数")
		return
	}
	if req.TemplateType < 0 || req.TemplateType > 1 {
		httpx.ErrorL(c, http.StatusBadRequest, "template_type 须为 0（普通）或 1（标准）")
		return
	}

	oplog.SetDetail(c, map[string]any{"draft_id": strconv.FormatInt(draftID, 10), "template_type": req.TemplateType})
	if err := svc.AddTemplate(c.Request.Context(), draftID, req.TemplateType); err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	a.d.Logger.Info("adminapi: 草稿加入模板库",
		"operator", adminsession.Subject(c), "draft_id", draftID, "template_type", req.TemplateType)
	httpx.NoData(c)
}

func templateIDParam(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id < 0 {
		httpx.ErrorL(c, http.StatusBadRequest, "id 须为非负整数")
		return 0, false
	}
	return id, true
}

func (a *API) platformDeleteTemplate(c *gin.Context) {
	svc, err := a.d.Registry.MPDev(c.Request.Context())
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	templateID, ok := templateIDParam(c)
	if !ok {
		return
	}

	oplog.SetDetail(c, map[string]any{"template_id": strconv.FormatInt(templateID, 10)})
	if err := svc.DeleteTemplate(c.Request.Context(), templateID); err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	// 微信已删除模板，即使客户端中断也给本地清理留出时间。
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 5*time.Second)
	defer cancel()
	if err := a.d.TemplatePolicies.Delete(ctx, templateID); err != nil {
		httpx.Fail(c, http.StatusInternalServerError, "清理已删除模板的可见性失败", err)
		return
	}
	a.d.Logger.Info("adminapi: 删除代码模板",
		"operator", adminsession.Subject(c), "template_id", templateID)
	httpx.NoData(c)
}

func (a *API) platformTemplateVisibility(c *gin.Context) {
	id, ok := templateIDParam(c)
	if !ok {
		return
	}
	var body struct {
		Visibility int             `json:"visibility"`
		TenantIDs  json.RawMessage `json:"tenant_ids"`
	}
	if c.ShouldBindJSON(&body) != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "请求体格式错误")
		return
	}
	var ids []int64
	if body.Visibility == mpdev.TemplatePrivate && body.TenantIDs != nil {
		var raw []string
		if json.Unmarshal(body.TenantIDs, &raw) != nil {
			httpx.ErrorL(c, http.StatusBadRequest, "tenant_ids 须为字符串数组")
			return
		}
		for _, s := range raw {
			tid, ok := parseTenantID(c, s)
			if !ok {
				return
			}
			ids = append(ids, *tid)
		}
	}
	oplog.SetDetail(c, map[string]any{"template_id": strconv.FormatInt(id, 10), "visibility": body.Visibility})
	err := a.d.TemplatePolicies.Save(c.Request.Context(), id, body.Visibility, ids)
	switch {
	case errors.Is(err, mpdev.ErrInvalidVisibility), errors.Is(err, mpdev.ErrInvalidTemplateTenant):
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
	case err != nil:
		httpx.Fail(c, http.StatusInternalServerError, "保存模板可见性失败", err)
	default:
		httpx.NoData(c)
	}
}
