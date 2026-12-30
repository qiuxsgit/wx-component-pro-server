package adminapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/filestorage"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpfiling"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/upstreamerr"
)

// MPFilingService 仅暴露脱敏后的申请和资料，不提供原件读取能力。
type MPFilingService interface {
	ScopeFor(context.Context, mpfiling.Scope) (mpfiling.Scope, error)
	Refresh(context.Context, mpfiling.Scope) (mpfiling.Overview, error)
	Options(context.Context, mpfiling.Scope, string) (any, error)
	Application(context.Context, mpfiling.Scope, int64) (mpfiling.Progress, error)
	SaveDraft(context.Context, mpfiling.Scope, mpfiling.DraftInput) (mpfiling.Draft, error)
	Action(context.Context, mpfiling.Scope, mpfiling.ActionInput) (mpfiling.Progress, error)
	DeleteDraft(context.Context, mpfiling.Scope, int64, int64) error
	PrepareMaterial(context.Context, mpfiling.Scope, mpfiling.MaterialInput) (filestorage.Form, error)
	BindMaterial(context.Context, mpfiling.Scope, mpfiling.MaterialInput) (mpfiling.Material, error)
	ListMaterials(context.Context, mpfiling.Scope, mpfiling.MaterialFilter) ([]mpfiling.Material, int, error)
	GetMaterial(context.Context, mpfiling.Scope, int64) (mpfiling.Material, error)
	MaterialImpact(context.Context, mpfiling.Scope, int64) (mpfiling.Material, error)
	AddMaterial(context.Context, mpfiling.Scope, mpfiling.MaterialInput) (mpfiling.Material, error)
	DeleteMaterial(context.Context, mpfiling.Scope, int64) error
}

type FilingRoute struct {
	Method, Path string
	Permission   tenantperm.Key
	Audit        string
	Handler      gin.HandlerFunc
}

func (a *API) registerFiling(g *gin.RouterGroup) {
	for _, r := range a.filingRoutes("", platformFilingScope) {
		if r.Method == http.MethodGet {
			g.GET(r.Path, r.Handler)
		} else {
			a.write(g, r.Method, r.Path, r.Audit, r.Handler)
		}
	}
}

func (h TenantAuthorizers) FilingRoutes(member tenantperm.Key, session func(*gin.Context) mpfiling.Scope) []FilingRoute {
	return h.api.filingRoutes(member, session)
}

type filingOperation func(*gin.Context, MPFilingService, mpfiling.Scope) (any, error)

// 两端复用同一份路由表。平台按账号反查空间，只有工作台注册资料删除。
func (a *API) filingRoutes(member tenantperm.Key, session func(*gin.Context) mpfiling.Scope) []FilingRoute {
	base := "/authorizers/:appid/filing"
	const library = "/tenants/:tid/filing-materials"
	if member != "" {
		base = "/tenants/:tid" + base
	}
	var routes []FilingRoute
	add := func(method, path string, perm tenantperm.Key, audit string, op filingOperation) {
		handler := a.filingHandler(session, perm, op)
		routes = append(routes, FilingRoute{method, path, perm, audit, handler})
	}
	const manage = tenantperm.MPFilingManage
	const view = tenantperm.MPMaterialView
	add("GET", base, member, "", filingOverview)
	add("POST", base+"/refresh", member, "mp.filing.refresh", filingOverview)
	add("GET", base+"/options", manage, "", filingOptions)
	add("GET", base+"/applications/:id", member, "", filingApplication)
	add("POST", base+"/draft", manage, "mp.filing.draft", saveFilingDraft)
	add("DELETE", base+"/draft/:id", manage, "mp.filing.discard", discardFilingDraft)
	add("POST", base+"/actions", manage, "mp.filing.action", filingAction)
	add("POST", base+"/upload-token", manage, "mp.filing.upload", prepareFilingUpload)
	add("POST", base+"/upload-confirm", manage, "mp.filing.bind", confirmFilingUpload)
	add("GET", library, view, "", filingMaterials)
	add("GET", library+"/:id", view, "", filingMaterial)
	add("POST", library, view, "mp.material.add", addFilingMaterial)
	add("POST", library+"/upload-token", view, "mp.material.upload", prepareFilingUpload)
	add("POST", library+"/upload-confirm", view, "mp.material.confirm", confirmFilingUpload)
	if member != "" {
		add("DELETE", library+"/:id", tenantperm.MPMaterialDelete, string(tenantperm.MPMaterialDelete), deleteFilingMaterial)
	}
	return routes
}

// 平台账号路由保留 TenantID=0，ScopeFor 按当前归属反查，客户端的页面空间只用于校验。
func platformFilingScope(c *gin.Context) mpfiling.Scope {
	id := adminsession.UserID(c)
	return mpfiling.Scope{Platform: true, Actor: id, SessionVersion: adminsession.SessionVersion(c), UpdatedBy: "平台管理员 " + strconv.FormatInt(id, 10)}
}

func (a *API) filingHandler(session func(*gin.Context) mpfiling.Scope, perm tenantperm.Key, op filingOperation) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		s := session(c)
		if s.Platform && c.Param("tid") != "" {
			id, ok := positiveParam(c, "tid")
			if !ok {
				return
			}
			s.TenantID = id
		}
		if c.Param("appid") != "" {
			app, ok := appIDParam(c)
			if !ok {
				return
			}
			s.AppID = app
		}
		ctx := c.Request.Context()
		svc, err := a.d.Registry.MPFiling(ctx)
		if err != nil {
			upstreamerr.MPFail(c, err)
			return
		}
		current, err := svc.ScopeFor(ctx, s)
		if err != nil {
			filingError(c, err, s.Platform)
			return
		}
		if s.Platform && s.AppID != "" && c.Query("tenant_id") != strconv.FormatInt(current.TenantID, 10) {
			filingError(c, errFilingOwnership, s.Platform)
			return
		}
		oplog.SetTarget(c, oplog.Target{TenantID: &current.TenantID, AppID: current.AppID})
		if perm == tenantperm.MPFilingManage && !current.Manage ||
			perm == tenantperm.MPMaterialView && !current.View ||
			perm == tenantperm.MPMaterialDelete && (!current.Delete || !current.View) {
			filingError(c, mpfiling.ErrScope, s.Platform)
			return
		}
		v, err := op(c, svc, current)
		if err != nil {
			filingError(c, err, s.Platform)
			return
		}
		httpx.OK(c, v)
	}
}

func filingOverview(c *gin.Context, svc MPFilingService, s mpfiling.Scope) (any, error) {
	o, err := svc.Refresh(c.Request.Context(), s)
	return struct {
		mpfiling.Overview
		Ownership string `json:"ownership"`
	}{o, s.Ownership}, err
}

func filingOptions(c *gin.Context, svc MPFilingService, s mpfiling.Scope) (any, error) {
	return svc.Options(c.Request.Context(), s, c.Query("key"))
}

var (
	errFilingOwnership = errors.New("账号归属已变化或页面信息不完整，请关闭旧页面并从当前工作空间重新打开")
	errFilingInput     = errors.New("请检查请求格式、编号和版本号")
	errFilingPage      = errors.New("页码须为正整数，每页数量须为 1 至 100")
	errAlreadyStored   = errors.New("文件已入库，申请已变更，未能关联。请重新加载草稿后核对材料")
	errFilingEvidence  = errors.New("请先向微信核实申请结果，选择核实依据并确认")
)

func filingID(raw string) (int64, error) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != raw {
		return 0, errFilingInput
	}
	return id, nil
}

func filingApplication(c *gin.Context, svc MPFilingService, s mpfiling.Scope) (any, error) {
	id, err := filingID(c.Param("id"))
	if err != nil {
		return nil, err
	}
	ctx := c.Request.Context()
	item, err := svc.Application(ctx, s, id)
	if err != nil || (item.Kind != "annual" && item.Kind != "auth") || (item.State != "authorizing" && item.State != "paying") {
		return item, err
	}
	// 详情不能绕过首页查单，重新给已支付的办理人展示旧授权或支付链接。
	overview, err := svc.Refresh(ctx, s)
	if err != nil {
		return nil, err
	}
	if overview.Current != nil && overview.Current.ID == item.ID {
		return *overview.Current, nil
	}
	// 查单期间申请可能已结束，只读回原申请。
	return svc.Application(ctx, s, id)
}

func saveFilingDraft(c *gin.Context, svc MPFilingService, s mpfiling.Scope) (any, error) {
	var in struct {
		mpfiling.DraftInput
		Ownership string `json:"ownership"`
	}
	if c.ContentType() != "application/json" || c.ShouldBindJSON(&in) != nil {
		return nil, errFilingInput
	}
	// 首次保存还没有可用于核对归属的申请 ID，必须核对打开表单时的绑定版本。
	if in.ID == "" && (in.Ownership == "" || in.Ownership != s.Ownership) {
		return nil, errFilingOwnership
	}
	return svc.SaveDraft(c.Request.Context(), s, in.DraftInput)
}

func discardFilingDraft(c *gin.Context, svc MPFilingService, s mpfiling.Scope) (any, error) {
	id, err := filingID(c.Param("id"))
	if err != nil {
		return nil, err
	}
	rev, err := filingID(c.Query("revision"))
	if err != nil {
		return nil, err
	}
	oplog.SetDetail(c, gin.H{"application_id": c.Param("id")})
	return nil, svc.DeleteDraft(c.Request.Context(), s, id, rev)
}

func filingAction(c *gin.Context, svc MPFilingService, s mpfiling.Scope) (any, error) {
	var in mpfiling.ActionInput
	if c.ContentType() != "application/json" || c.ShouldBindJSON(&in) != nil {
		return nil, errFilingInput
	}
	if _, err := filingID(in.ID); err != nil || in.Revision <= 0 {
		return nil, errFilingInput
	}
	details := gin.H{"application_id": in.ID, "action": in.Action}
	switch in.Action {
	case "resolve":
		if !s.Platform {
			return nil, mpfiling.ErrScope
		}
		if !in.Confirm || in.Evidence != "not_received" && in.Evidence != "closed_by_wechat" {
			return nil, errFilingEvidence
		}
		details["evidence"] = in.Evidence
	case "submit", "refill", "verify", "finish-preparation":
	default:
		return nil, errFilingInput
	}
	oplog.SetDetail(c, details)
	return svc.Action(c.Request.Context(), s, in)
}

func prepareFilingUpload(c *gin.Context, svc MPFilingService, s mpfiling.Scope) (any, error) {
	var in mpfiling.MaterialInput
	if c.ContentType() != "application/json" || c.ShouldBindJSON(&in) != nil {
		return nil, errFilingInput
	}
	return svc.PrepareMaterial(c.Request.Context(), s, in)
}

func confirmFilingUpload(c *gin.Context, svc MPFilingService, s mpfiling.Scope) (any, error) {
	var in mpfiling.MaterialInput
	if c.ContentType() != "application/json" || c.ShouldBindJSON(&in) != nil {
		return nil, errFilingInput
	}
	item, err := svc.BindMaterial(c.Request.Context(), s, in)
	if item.Category != "" && errors.Is(err, mpfiling.ErrConflict) {
		return nil, errAlreadyStored
	}
	return item, err
}

func filingMaterials(c *gin.Context, svc MPFilingService, s mpfiling.Scope) (any, error) {
	page, err := strconv.Atoi(c.DefaultQuery("page", "1"))
	size, sizeErr := strconv.Atoi(c.DefaultQuery("page_size", "20"))
	if err != nil || sizeErr != nil || page < 1 || size < 1 || size > 100 {
		return nil, errFilingPage
	}
	f := mpfiling.MaterialFilter{
		Page: page, PageSize: size, Category: c.Query("category"), Purpose: c.Query("purpose"),
		Query: c.Query("q"), SubjectID: c.Query("subject_id"), PersonID: c.Query("person_id"),
	}
	items, total, err := svc.ListMaterials(c.Request.Context(), s, f)
	return gin.H{"items": items, "total": total, "delete": s.Delete}, err
}

func filingMaterial(c *gin.Context, svc MPFilingService, s mpfiling.Scope) (any, error) {
	id, err := filingID(c.Param("id"))
	if err != nil {
		return nil, err
	}
	if c.Query("impact") == "1" {
		return svc.MaterialImpact(c.Request.Context(), s, id)
	}
	return svc.GetMaterial(c.Request.Context(), s, id)
}

func addFilingMaterial(c *gin.Context, svc MPFilingService, s mpfiling.Scope) (any, error) {
	var in mpfiling.MaterialInput
	if c.ContentType() != "application/json" || c.ShouldBindJSON(&in) != nil {
		return nil, errFilingInput
	}
	return svc.AddMaterial(c.Request.Context(), s, in)
}

func deleteFilingMaterial(c *gin.Context, svc MPFilingService, s mpfiling.Scope) (any, error) {
	id, err := filingID(c.Param("id"))
	if err != nil {
		return nil, err
	}
	oplog.SetDetail(c, gin.H{"material_id": c.Param("id")})
	return nil, svc.DeleteMaterial(c.Request.Context(), s, id)
}

func filingError(c *gin.Context, err error, platform bool) {
	switch {
	case errors.Is(err, mpfiling.ErrScope):
		if platform {
			// 管理端的 403 会触发初始化向导。
			httpx.ErrorL(c, http.StatusConflict, "请核对小程序授权、权限集和当前工作空间归属")
		} else {
			httpx.ErrorS(c, httpx.SubForbidden, mpfiling.ErrScope.Error()+"，请刷新页面或联系管理员")
		}
	case errors.Is(err, mpfiling.ErrCleanupDeferred):
		httpx.ErrorL(c, http.StatusConflict, mpfiling.ErrCleanupDeferred.Error())
	case errors.Is(err, mpfiling.ErrCleanup):
		httpx.ErrorL(c, http.StatusConflict, "资料已停用，原件待清理。请核对原存储访问权限后重试删除")
	case errors.Is(err, errFilingOwnership), errors.Is(err, mpfiling.ErrConflict), errors.Is(err, mpfiling.ErrUnknown), errors.Is(err, mpfiling.ErrSending), errors.Is(err, errAlreadyStored):
		httpx.ErrorL(c, http.StatusConflict, err.Error())
	case errors.Is(err, mpfiling.ErrMaterial):
		httpx.ErrorL(c, http.StatusBadRequest, mpfiling.ErrMaterial.Error()+"，请重新选择或上传")
	case errors.Is(err, mpfiling.ErrWeChat):
		httpx.ErrorL(c, http.StatusBadGateway, mpfiling.ErrWeChat.Error())
	case errors.Is(err, mpfiling.ErrRejected):
		httpx.ErrorL(c, http.StatusBadRequest, err.Error()+"，请刷新查看详情")
	case errors.Is(err, mpfiling.ErrInvalidDraft), errors.Is(err, errFilingInput), errors.Is(err, errFilingPage), errors.Is(err, errFilingEvidence):
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
	case errors.Is(err, filestorage.ErrOrigin):
		httpx.ErrorL(c, http.StatusConflict, "文件所属存储已变更，请联系平台恢复原存储访问")
	case errors.Is(err, filestorage.ErrInvalid):
		httpx.ErrorL(c, http.StatusBadRequest, "请核对文件格式、大小和上传凭证后重新上传")
	case errors.Is(err, filestorage.ErrNotConfigured), errors.Is(err, filestorage.ErrUnavailable):
		httpx.ErrorL(c, http.StatusServiceUnavailable, "文件存储不可用，请联系平台检查存储配置")
	default:
		httpx.Fail(c, http.StatusInternalServerError, "认证与备案操作失败，请刷新后核对进度", err)
	}
}
