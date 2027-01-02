package adminapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpversion"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/upstreamerr"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

// registerMP 挂代小程序开发的端点。全部在 /authorizers/:appid 下 ——
// 它们都是"代某个授权方做事"，与平台区的模板库（服务商级）不是一回事。
func (a *API) registerMP(g *gin.RouterGroup) {
	mp := g.Group("/authorizers/:appid")
	a.registerOAMessages(mp)
	mp.GET("/slots", a.mpSlots)
	mp.GET("/versions", a.mpVersions)
	mp.GET("/audits", a.mpAudits)
	for _, r := range a.screenshotRoutes("", a.screenshotAdmin) {
		if r.Method == http.MethodGet {
			mp.GET(r.Path, r.Handler)
		} else {
			a.write(mp, r.Method, r.Path, r.AuditAction(), r.Handler)
		}
	}
	a.write(mp, http.MethodPost, "/commit", string(tenantperm.MPCodeCommit), a.mpCommit)
	mp.GET("/qrcode", a.mpQRCode)
	a.write(mp, http.MethodPost, "/audit", string(tenantperm.MPAudit), func(c *gin.Context) { a.mpSubmitAudit(c, nil) })
	a.write(mp, http.MethodPut, "/versions/:id/auto-release", string(tenantperm.MPRelease), a.mpSetAutoRelease)
	a.write(mp, http.MethodDelete, "/audit", string(tenantperm.MPAudit), a.mpWithdrawAudit)
	a.write(mp, http.MethodPost, "/release", string(tenantperm.MPRelease), a.mpRelease)
	mp.GET("/history-versions", a.mpHistoryVersions)
	a.write(mp, http.MethodPost, "/revert", string(tenantperm.MPRelease), a.mpRevert)
	mp.GET("/domain", a.mpGetDomain)
	a.write(mp, http.MethodPost, "/domain", string(tenantperm.MPDomain), a.mpSetDomain)
	mp.GET("/business-domain", a.mpBusinessDomains)
	a.write(mp, http.MethodPost, "/business-domain", string(tenantperm.MPDomain), a.mpChangeBusinessDomains)
	mp.GET("/privacy", a.mpGetPrivacy)
	for _, r := range append(a.mpSettingsRoutes(""), a.subscribeRoutes("", nil, nil)...) {
		if r.Method == http.MethodGet {
			mp.GET(r.Path, r.Handler)
		} else {
			a.write(mp, r.Method, r.Path, string(r.Permission), r.Handler)
		}
	}
	a.write(mp, http.MethodPost, "/privacy", string(tenantperm.MPPrivacy), a.mpSetPrivacy)
	a.write(mp, http.MethodPost, "/privacy/file", "mp.privacy.file.upload", a.mpUploadPrivacyFile)
	a.write(mp, http.MethodPost, "/sync", string(tenantperm.MPAudit), a.mpSync)
}

// mpService 取服务并做 appid 校验，两件事一起做省得每个 handler 抄一遍。
func (a *API) mpService(c *gin.Context) (MPDevService, string, bool) {
	appID, ok := appIDParam(c)
	if !ok {
		return nil, "", false
	}
	svc, err := a.d.Registry.MPDev(c.Request.Context())
	if err != nil {
		upstreamerr.MPFail(c, err)
		return nil, "", false
	}
	return svc, appID, true
}

// versionJSON 逐字段显式构造版本行的出参。
//
// [重要] 不直接序列化 *mpversion.Version：将来给它加字段时，直接序列化会
// 静默把新字段带出去。id 类字段一律以字符串出参 —— BIGINT 超出 JS 安全整数范围。
func versionJSON(v *mpversion.Version) gin.H { return versionWithCounts(v, nil) }

func versionWithCounts(v *mpversion.Version, counts map[int64]int) gin.H {
	if v == nil {
		return nil
	}
	return gin.H{
		"id":                     strconv.FormatInt(v.ID, 10),
		"authorizer_appid":       v.AuthorizerAppID,
		"template_id":            strconv.FormatInt(v.TemplateID, 10),
		"user_version":           v.UserVersion,
		"user_desc":              v.UserDesc,
		"ext_json":               v.ExtJSON,
		"stage":                  v.Stage,
		"audit_id":               strconv.FormatInt(v.AuditID, 10),
		"auto_release":           v.AutoRelease,
		"auto_release_status":    v.AutoReleaseStatus,
		"auto_release_error":     v.AutoReleaseError,
		"audit_reason":           v.AuditReason,
		"audit_screenshot":       v.AuditScreenshot,
		"audit_screenshot_count": counts[v.ID],
		"note":                   v.Note,
		"committed_at":           v.CommittedAt,
		"audited_at":             v.AuditedAt,
		"released_at":            v.ReleasedAt,
		"created_at":             v.CreatedAt,
		"updated_at":             v.UpdatedAt,
	}
}

func (a *API) mpSlots(c *gin.Context) {
	svc, appID, ok := a.mpService(c)
	if !ok {
		return
	}
	slots, err := svc.Slots(c.Request.Context(), appID)
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	counts := screenshotCounts(c, svc, appID, slots.Trial, slots.Auditing, slots.Released, slots.Approved)
	// 四个槽位是并行的，任一为 null 表示该格为空 —— 前端据此决定哪些操作可用。
	httpx.OK(c, gin.H{
		"trial":    versionWithCounts(slots.Trial, counts),
		"auditing": versionWithCounts(slots.Auditing, counts),
		"released": versionWithCounts(slots.Released, counts),
		"approved": versionWithCounts(slots.Approved, counts),
	})
}

// listVersions 是 /versions 与 /audits 的共同实现，只差 onlyAudited。
func (a *API) listVersions(c *gin.Context, onlyAudited bool) {
	svc, appID, ok := a.mpService(c)
	if !ok {
		return
	}
	limit := clampInt(c.Query("limit"), defaultPageSize, 1, maxPageSize)
	offset := clampInt(c.Query("offset"), 0, 0, 1<<20)

	items, total, err := svc.ListVersions(c.Request.Context(), appID, onlyAudited, limit, offset)
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	counts := screenshotCounts(c, svc, appID, items...)
	out := make([]gin.H, 0, len(items))
	for _, v := range items {
		out = append(out, versionWithCounts(v, counts))
	}
	httpx.OK(c, gin.H{"items": out, "total": total, "limit": limit, "offset": offset})
}

func (a *API) mpVersions(c *gin.Context) { a.listVersions(c, false) }

// mpAudits 只列提审过的行 —— 「审核记录」页要的就是这一份。
func (a *API) mpAudits(c *gin.Context) { a.listVersions(c, true) }

func (a *API) mpCommit(c *gin.Context) {
	a.commit(c, nil)
}

func (a *API) commit(c *gin.Context, visible func(*gin.Context, int64) bool) {
	svc, appID, ok := a.mpService(c)
	if !ok {
		return
	}

	var req struct {
		// template_id 以字符串收发：与本组其它 id 保持一致，避免前端 Number 溢出。
		TemplateID string `json:"template_id"`
		workspaceCommit
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "请求体格式错误")
		return
	}
	templateID, err := strconv.ParseInt(req.TemplateID, 10, 64)
	if err != nil || templateID < 0 {
		httpx.ErrorL(c, http.StatusBadRequest, "template_id 必填且须为非负整数")
		return
	}
	if strings.TrimSpace(req.UserVersion) == "" {
		httpx.ErrorL(c, http.StatusBadRequest, "user_version 必填")
		return
	}

	oplog.SetDetail(c, map[string]any{"template_id": req.TemplateID, "user_version": req.UserVersion})
	if visible != nil && (!visible(c, templateID) || !req.prepare(c, appID)) {
		return
	}
	if !a.allowAuthorizerWrite(c) {
		return
	}
	v, err := svc.Commit(c.Request.Context(), appID, mpdev.CommitInput{
		TemplateID:  templateID,
		UserVersion: req.UserVersion,
		UserDesc:    req.UserDesc,
		ExtJSON:     req.ExtJSON,
	})
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	a.d.Logger.Info("adminapi: 上传体验版",
		"operator", adminsession.Subject(c), "appid", appID, "user_version", req.UserVersion)
	httpx.OK(c, versionJSON(v))
}

// mpQRCode 返回体验版二维码的图片二进制。
//
// [重要] 这是本组**唯一**不套信封的成功响应（设计 §10 的 📡）。失败时仍走标准
// 信封（HTTP 恒 200 + JSON），前端据 Content-Type 分辨：不这么做的话，
// 一次失败在 <img> 里只会表现为一张破图，什么线索都没有。
func (a *API) mpQRCode(c *gin.Context) {
	svc, appID, ok := a.mpService(c)
	if !ok {
		return
	}
	body, contentType, err := svc.QRCode(c.Request.Context(), appID, c.Query("path"))
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	if contentType == "" {
		contentType = "image/jpeg"
	}
	c.Data(http.StatusOK, contentType, body)
}

func (a *API) mpSubmitAudit(c *gin.Context, canRelease func(*gin.Context) bool) {
	svc, appID, ok := a.mpService(c)
	if !ok {
		return
	}

	var req struct {
		VersionID    int64   `json:"version_id,string"`
		AutoRelease  bool    `json:"auto_release"`
		VersionDesc  *string `json:"version_desc"`
		FeedbackInfo string  `json:"feedback_info"`
		// ItemList 透传给微信：类目覆盖的结构微信改过多次，在本层复刻只会成为负担。
		// 留空是正常用法 —— 微信按小程序自己配置的服务类目处理。
		ItemList []map[string]any `json:"item_list"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "请求体格式错误")
		return
	}

	if len(req.ItemList) > 5 {
		httpx.ErrorL(c, http.StatusBadRequest, "最多选择 5 个提审类目")
		return
	}
	if req.AutoRelease {
		if canRelease != nil && !canRelease(c) {
			return
		}
		if req.VersionID <= 0 {
			httpx.ErrorL(c, http.StatusBadRequest, "请选择要提审的体验版")
			return
		}
	}
	in := mpdev.AuditInput{VersionID: req.VersionID, AutoRelease: req.AutoRelease, UseTrialDescription: req.VersionDesc == nil && canRelease != nil, FeedbackInfo: req.FeedbackInfo}
	if req.VersionDesc != nil {
		in.VersionDesc = *req.VersionDesc
	}
	if len(req.ItemList) > 0 {
		in.ItemList = req.ItemList
	}

	if !a.allowAuthorizerWrite(c) {
		return
	}
	v, err := svc.SubmitAudit(c.Request.Context(), appID, in)
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	oplog.SetDetail(c, map[string]any{"version_id": strconv.FormatInt(v.ID, 10), "audit_id": strconv.FormatInt(v.AuditID, 10), "auto_release": in.AutoRelease})
	a.d.Logger.Info("adminapi: 提交审核",
		"operator", adminsession.Subject(c), "appid", appID, "audit_id", v.AuditID)
	httpx.OK(c, versionJSON(v))
}

func (a *API) mpSetAutoRelease(c *gin.Context) {
	svc, appID, ok := a.mpService(c)
	if !ok {
		return
	}
	var req struct {
		AuditID     int64 `json:"audit_id,string"`
		AutoRelease *bool `json:"auto_release"`
	}
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 || c.ShouldBindJSON(&req) != nil || req.AuditID <= 0 || req.AutoRelease == nil {
		httpx.ErrorL(c, http.StatusBadRequest, "请指定版本、审核单号和自动发布设置")
		return
	}
	if !a.allowAuthorizerWrite(c) {
		return
	}
	v, err := svc.SetAutoRelease(c.Request.Context(), appID, id, req.AuditID, *req.AutoRelease)
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	oplog.SetDetail(c, map[string]any{"version_id": strconv.FormatInt(v.ID, 10), "audit_id": strconv.FormatInt(v.AuditID, 10), "auto_release": v.AutoRelease})
	httpx.OK(c, versionJSON(v))
}

func (a *API) mpWithdrawAudit(c *gin.Context) {
	svc, appID, ok := a.mpService(c)
	if !ok {
		return
	}
	if !a.allowAuthorizerWrite(c) {
		return
	}
	v, err := svc.WithdrawAudit(c.Request.Context(), appID)
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	a.d.Logger.Info("adminapi: 撤回审核", "operator", adminsession.Subject(c), "appid", appID)
	httpx.OK(c, versionJSON(v))
}

func (a *API) mpRelease(c *gin.Context) {
	svc, appID, ok := a.mpService(c)
	if !ok {
		return
	}
	var req struct {
		VersionID int64  `json:"version_id,string"`
		AuditID   *int64 `json:"audit_id,string"`
	}
	if c.ShouldBindJSON(&req) != nil || req.VersionID <= 0 || req.AuditID == nil || *req.AuditID < 0 {
		upstreamerr.MPFail(c, mpdev.ErrVersionChanged)
		return
	}
	if !a.allowAuthorizerWrite(c) {
		return
	}
	v, err := svc.Release(c.Request.Context(), appID, req.VersionID, *req.AuditID)
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	oplog.SetDetail(c, map[string]any{"version_id": strconv.FormatInt(v.ID, 10), "user_version": v.UserVersion})
	a.d.Logger.Info("adminapi: 发布线上版",
		"operator", adminsession.Subject(c), "appid", appID, "user_version", v.UserVersion)
	httpx.OK(c, versionJSON(v))
}

func (a *API) mpHistoryVersions(c *gin.Context) {
	svc, appID, ok := a.mpService(c)
	if !ok {
		return
	}
	vs, err := svc.HistoryVersions(c.Request.Context(), appID)
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	httpx.OK(c, gin.H{"items": historyJSON(vs)})
}

func historyJSON(vs []wxopen.HistoryVersion) []gin.H {
	out := make([]gin.H, 0, len(vs))
	for _, v := range vs {
		out = append(out, gin.H{
			"user_version": v.UserVersion,
			"user_desc":    v.UserDesc,
			"commit_time":  v.CommitTime,
		})
	}
	return out
}

func (a *API) mpRevert(c *gin.Context) {
	svc, appID, ok := a.mpService(c)
	if !ok {
		return
	}
	var req struct {
		// AppVersion 为空表示回退到上一个版本（微信的默认行为）。
		AppVersion string `json:"app_version"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "请求体格式错误")
		return
	}

	oplog.SetDetail(c, map[string]any{"app_version": req.AppVersion})
	if !a.allowAuthorizerWrite(c) {
		return
	}
	if err := svc.Revert(c.Request.Context(), appID, req.AppVersion); err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	a.d.Logger.Info("adminapi: 回退线上版",
		"operator", adminsession.Subject(c), "appid", appID, "app_version", req.AppVersion)
	httpx.NoData(c)
}

func (a *API) mpSync(c *gin.Context) {
	svc, appID, ok := a.mpService(c)
	if !ok {
		return
	}
	if !a.allowAuthorizerWrite(c) {
		return
	}
	res, err := svc.SyncFromWeixin(c.Request.Context(), appID)
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}

	out := gin.H{
		"audit_applied":    res.AuditApplied,
		"history_versions": historyJSON(res.HistoryVersions),
		"audit":            nil,
	}
	if res.Audit != nil {
		out["audit"] = gin.H{
			"audit_id":     strconv.FormatInt(res.Audit.AuditID, 10),
			"status":       res.Audit.Status,
			"reason":       res.Audit.Reason,
			"screenshot":   res.Audit.ScreenShot,
			"user_version": res.Audit.UserVersion,
		}
	}
	a.d.Logger.Info("adminapi: 与微信校准",
		"operator", adminsession.Subject(c), "appid", appID, "audit_applied", res.AuditApplied)
	httpx.OK(c, out)
}

func domainsJSON(d *wxopen.Domains) gin.H {
	if d == nil {
		return nil
	}
	// 显式初始化为空切片：nil 会序列化成 null，前端得多写四处判空。
	norm := func(s []string) []string {
		if s == nil {
			return []string{}
		}
		return s
	}
	return gin.H{
		"requestdomain":   norm(d.RequestDomain),
		"wsrequestdomain": norm(d.WsRequestDomain),
		"uploaddomain":    norm(d.UploadDomain),
		"downloaddomain":  norm(d.DownloadDomain),
	}
}

func (a *API) mpGetDomain(c *gin.Context) {
	svc, appID, ok := a.mpService(c)
	if !ok {
		return
	}
	d, err := svc.Domains(c.Request.Context(), appID)
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	// configured 与 effective 不一致是正常状态（改了域名但还没发布新版）。
	httpx.OK(c, gin.H{"configured": domainsJSON(d.Configured), "effective": domainsJSON(d.Effective)})
}

func (a *API) mpSetDomain(c *gin.Context) {
	svc, appID, ok := a.mpService(c)
	if !ok {
		return
	}
	var req struct {
		Action          string   `json:"action"`
		RequestDomain   []string `json:"requestdomain"`
		WsRequestDomain []string `json:"wsrequestdomain"`
		UploadDomain    []string `json:"uploaddomain"`
		DownloadDomain  []string `json:"downloaddomain"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "请求体格式错误")
		return
	}
	if !mpdev.ValidDomainAction(req.Action) {
		httpx.ErrorL(c, http.StatusBadRequest, "action 须为 add/delete/set/get")
		return
	}

	if !a.allowAuthorizerWrite(c) {
		return
	}
	out, err := svc.SetDomains(c.Request.Context(), appID, req.Action, wxopen.Domains{
		RequestDomain:   req.RequestDomain,
		WsRequestDomain: req.WsRequestDomain,
		UploadDomain:    req.UploadDomain,
		DownloadDomain:  req.DownloadDomain,
	})
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	a.d.Logger.Info("adminapi: 修改服务器域名",
		"operator", adminsession.Subject(c), "appid", appID, "action", req.Action)
	httpx.OK(c, domainsJSON(out))
}

func (a *API) mpBusinessDomains(c *gin.Context) {
	svc, appID, ok := a.mpService(c)
	if !ok {
		return
	}
	settings, err := svc.BusinessDomains(c.Request.Context(), appID)
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	httpx.OK(c, gin.H{"configured": settings.Configured, "effective": settings.Effective})
}

func (a *API) mpChangeBusinessDomains(c *gin.Context) {
	svc, appID, ok := a.mpService(c)
	if !ok {
		return
	}
	var req struct {
		Action  string   `json:"action"`
		Domains []string `json:"domains"`
	}
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	if decoder.Decode(&req) != nil || decoder.Decode(new(any)) != io.EOF {
		httpx.ErrorL(c, http.StatusBadRequest, "请只提交 action 和 domains")
		return
	}
	if req.Action != mpdev.DomainActionAdd && req.Action != mpdev.DomainActionDelete || len(req.Domains) == 0 {
		httpx.ErrorL(c, http.StatusBadRequest, "action 须为 add 或 delete，domains 不能为空")
		return
	}
	if !a.allowAuthorizerWrite(c) {
		return
	}
	oplog.SetDetail(c, map[string]any{"action": req.Action, "count": len(req.Domains)})
	err := svc.ChangeBusinessDomains(c.Request.Context(), appID, req.Action, req.Domains)
	if errors.Is(err, mpdev.ErrDomainInvalid) || errors.Is(err, mpdev.ErrDomainUnknown) {
		domainError(c, err)
		return
	}
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	httpx.NoData(c)
}

func privacyJSON(p *wxopen.PrivacySetting) gin.H {
	items := make([]gin.H, 0, len(p.SettingList))
	for _, it := range p.SettingList {
		items = append(items, gin.H{
			"privacy_key":   it.PrivacyKey,
			"privacy_text":  it.PrivacyText,
			"privacy_label": it.PrivacyLabel,
		})
	}
	list := p.PrivacyList
	if list == nil {
		list = []string{}
	}
	descriptions := p.Descriptions.Items
	if descriptions == nil {
		descriptions = []wxopen.PrivacyDescription{}
	}
	return gin.H{
		"code_exist":   p.CodeExist,
		"privacy_list": list,
		"privacy_desc": descriptions,
		"setting_list": items,
		"update_time":  p.UpdateTime,
		"owner_setting": gin.H{
			"contact_email":          p.OwnerSetting.ContactEmail,
			"contact_phone":          p.OwnerSetting.ContactPhone,
			"contact_qq":             p.OwnerSetting.ContactQQ,
			"contact_weixin":         p.OwnerSetting.ContactWeixin,
			"ext_file_media_id":      p.OwnerSetting.ExtFileMediaID,
			"notice_method":          p.OwnerSetting.NoticeMethod,
			"store_expire_timestamp": p.OwnerSetting.StoreExpireTimestamp,
		},
	}
}

func (a *API) mpGetPrivacy(c *gin.Context) {
	version := wxopen.PrivacyDevelopment
	if value, provided := c.GetQuery("privacy_ver"); provided {
		switch value {
		case "1":
			version = wxopen.PrivacyOnline
		case "2":
		default:
			httpx.ErrorL(c, http.StatusBadRequest, "privacy_ver 必须是 1 或 2")
			return
		}
	}
	svc, appID, ok := a.mpService(c)
	if !ok {
		return
	}
	p, err := svc.Privacy(c.Request.Context(), appID, version)
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	httpx.OK(c, privacyJSON(p))
}

func (a *API) privacyWriteAllowed(c *gin.Context, action string) bool {
	if a.recheckOwnership == nil {
		return true
	}
	oplog.SetDetail(c, map[string]any{"action": action})
	if c.GetHeader("X-Workspace-Request") != "1" {
		httpx.ErrorL(c, http.StatusBadRequest, "请从工作台提交隐私指引修改")
		return false
	}
	return true
}

func (a *API) mpUploadPrivacyFile(c *gin.Context) {
	svc, appID, ok := a.mpService(c)
	if !ok || !a.privacyWriteAllowed(c, "upload") {
		return
	}
	const maxFileBytes = 100 * 1024
	// 为 multipart 边界和头部留空间，同时限制整个请求体。
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxFileBytes+8*1024)
	file, header, err := c.Request.FormFile("file")
	if err != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "请选择不超过 100 KB 的 TXT 文件")
		return
	}
	defer file.Close() //nolint:errcheck // 只读文件
	if !strings.EqualFold(path.Ext(header.Filename), ".txt") || header.Size == 0 || header.Size > maxFileBytes {
		httpx.ErrorL(c, http.StatusBadRequest, "请选择非空且不超过 100 KB 的 TXT 文件")
		return
	}
	id, err := svc.UploadPrivacyFile(c.Request.Context(), appID, header.Filename, file, func() bool {
		return a.allowAuthorizerWrite(c)
	})
	if errors.Is(err, mpdev.ErrPrivacyWriteDenied) {
		return // 复核已返回错误信封。
	}
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	httpx.OK(c, gin.H{"ext_file_media_id": id})
}

var privacyPeriod = regexp.MustCompile(`^[1-9][0-9]*天$`)

func (a *API) mpSetPrivacy(c *gin.Context) {
	svc, appID, ok := a.mpService(c)
	if !ok || !a.privacyWriteAllowed(c, "save") {
		return
	}
	var req struct {
		OwnerSetting struct {
			ContactEmail   string `json:"contact_email"`
			ContactPhone   string `json:"contact_phone"`
			ContactQQ      string `json:"contact_qq"`
			ContactWeixin  string `json:"contact_weixin"`
			ExtFileMediaID string `json:"ext_file_media_id"`
			NoticeMethod   string `json:"notice_method"`
			StoreExpire    string `json:"store_expire_timestamp"`
		} `json:"owner_setting"`
		// SettingList 为 null 表示"不动隐私类型说明"，service 会用当前配置补齐 ——
		// 微信那个接口是全量覆盖，漏传等于删除。
		SettingList []struct {
			PrivacyKey  string `json:"privacy_key"`
			PrivacyText string `json:"privacy_text"`
		} `json:"setting_list"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "请求体格式错误")
		return
	}

	if a.recheckOwnership != nil {
		o := &req.OwnerSetting
		if strings.TrimSpace(o.ContactEmail+o.ContactPhone+o.ContactQQ+o.ContactWeixin) == "" || strings.TrimSpace(o.NoticeMethod) == "" {
			httpx.ErrorL(c, http.StatusBadRequest, "请填写至少一种联系方式和通知方式")
			return
		}
		o.StoreExpire = strings.TrimSpace(o.StoreExpire)
		if o.StoreExpire != "" && !privacyPeriod.MatchString(o.StoreExpire) {
			httpx.ErrorL(c, http.StatusBadRequest, "保存期限请填写正整数天数，例如 30天，或留空")
			return
		}
	}

	var items []wxopen.PrivacySettingItem
	if req.SettingList != nil {
		items = make([]wxopen.PrivacySettingItem, 0, len(req.SettingList))
		for _, it := range req.SettingList {
			items = append(items, wxopen.PrivacySettingItem{
				PrivacyKey: it.PrivacyKey, PrivacyText: it.PrivacyText,
			})
		}
	}

	p, err := svc.SetPrivacy(c.Request.Context(), appID, wxopen.PrivacyOwnerSetting{
		ContactEmail:         req.OwnerSetting.ContactEmail,
		ContactPhone:         req.OwnerSetting.ContactPhone,
		ContactQQ:            req.OwnerSetting.ContactQQ,
		ContactWeixin:        req.OwnerSetting.ContactWeixin,
		ExtFileMediaID:       req.OwnerSetting.ExtFileMediaID,
		NoticeMethod:         req.OwnerSetting.NoticeMethod,
		StoreExpireTimestamp: req.OwnerSetting.StoreExpire,
	}, items, func() bool { return a.allowAuthorizerWrite(c) })
	if errors.Is(err, mpdev.ErrPrivacyWriteDenied) {
		return // 复核已返回错误信封。
	}
	if errors.Is(err, mpdev.ErrPrivacyItems) {
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
		return
	}
	if a.recheckOwnership != nil && errors.Is(err, mpdev.ErrPrivacyReadback) {
		httpx.OK(c, gin.H{"readback_failed": true})
		return
	}
	if err != nil {
		upstreamerr.MPFail(c, err)
		return
	}
	a.d.Logger.Info("adminapi: 更新隐私协议", "operator", adminsession.Subject(c), "appid", appID)
	httpx.OK(c, privacyJSON(p))
}
