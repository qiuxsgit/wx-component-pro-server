package adminapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpregistration"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
)

type RegistrationService interface {
	ListSources(context.Context, int64) ([]mpregistration.Source, error)
	Start(context.Context, mpregistration.Actor, string, string, int64) (mpregistration.StartResult, error)
	StartDirect(context.Context, mpregistration.Actor, mpregistration.DirectInput) (mpregistration.StartResult, error)
	Search(context.Context, mpregistration.Actor, mpregistration.Filter) ([]mpregistration.Attempt, int64, error)
	Latest(context.Context, mpregistration.Actor) (*mpregistration.Attempt, error)
	Get(context.Context, mpregistration.Actor, int64) (mpregistration.Attempt, error)
	Confirm(context.Context, mpregistration.Actor, int64, string, string, string, func(context.Context) error) (mpregistration.Attempt, error)
	Cancel(context.Context, mpregistration.Actor, int64) (mpregistration.Attempt, error)
	Refresh(context.Context, mpregistration.Actor, int64) (mpregistration.Attempt, error)
	Resolve(context.Context, mpregistration.Actor, int64, mpregistration.Resolution) (mpregistration.Attempt, error)
}

// RegistrationHTTP shares the request and response contract. Each login system
// supplies its own actor and permission checks.
type RegistrationHTTP struct {
	Service RegistrationService
	Bridge  *mpregistration.Bridge
	Actor   func(*gin.Context) mpregistration.Actor
	Recheck func(context.Context, *gin.Context, mpregistration.Actor) error
}

const RegistrationBase = "/tenants/:tid/mini-program-registrations"
const RegistrationSources = "/tenants/:tid/mini-program-registration-sources"

func (a *API) registerMiniProgramRegistration(auth *gin.RouterGroup) {
	g := auth.Group("", a.registrationScope)
	h := RegistrationHTTP{Service: a.d.Registration, Bridge: a.d.RegistrationBridge, Actor: func(c *gin.Context) mpregistration.Actor {
		return mpregistration.Actor{Platform: true, AccountID: adminsession.UserID(c), SessionVersion: adminsession.SessionVersion(c), TenantID: c.GetInt64("registration.tenant")}
	}, Recheck: a.recheckRegistration}
	const prefix = RegistrationBase
	g.GET(RegistrationSources, h.Sources)
	g.GET(prefix, h.List)
	g.GET(prefix+"/:attempt_id", h.Get)
	a.write(g, "POST", prefix, "mp.registration.start", h.Start)
	a.write(g, "POST", prefix+"/:attempt_id/resume", "mp.registration.resume", h.Resume)
	a.write(g, "POST", prefix+"/:attempt_id/cancel", "mp.registration.cancel", h.Cancel)
	a.write(g, "POST", prefix+"/:attempt_id/refresh", "mp.registration.refresh", h.Refresh)
	a.write(g, "POST", prefix+"/:attempt_id/resolve", "mp.registration.resolve", h.Resolve)
}

func (a *API) registrationScope(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if role := adminsession.Role(c); role != adminuser.RoleOwner && role != adminuser.RoleAdmin {
		httpx.ErrorS(c, httpx.SubForbidden, "无权办理小程序注册")
		c.Abort()
		return
	}
	id, ok := positiveParam(c, "tid")
	if !ok {
		c.Abort()
		return
	}
	row, err := a.d.Tenants.Get(c.Request.Context(), id)
	if err != nil {
		tenantOperationError(c, err)
		c.Abort()
		return
	}
	if row.Status != tenant.StatusActive {
		httpx.ErrorS(c, httpx.SubTenantDisabled, "工作空间已停用")
		c.Abort()
		return
	}
	c.Set("registration.tenant", id)
	c.Next()
}

func (a *API) recheckRegistration(ctx context.Context, _ *gin.Context, actor mpregistration.Actor) error {
	user, err := a.d.Users.GetByID(ctx, actor.AccountID)
	if err != nil {
		return err
	}
	if user.Status != 1 || user.SessionVersion != actor.SessionVersion || (user.Role != adminuser.RoleOwner && user.Role != adminuser.RoleAdmin) {
		return adminsession.ErrNoSession
	}
	row, err := a.d.Tenants.Get(ctx, actor.TenantID)
	if err != nil {
		return err
	}
	if row.Status != tenant.StatusActive {
		return tenant.ErrDisabled
	}
	return nil
}

func registrationError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, mpregistration.ErrNotFound), errors.Is(err, tenant.ErrNotFound), errors.Is(err, tenant.ErrNotMember):
		httpx.ErrorS(c, httpx.SubNotFound, "注册申请不存在")
	case errors.Is(err, mpregistration.ErrSource):
		httpx.ErrorL(c, http.StatusUnprocessableEntity, err.Error())
	case errors.Is(err, mpregistration.ErrOrigin), errors.Is(err, mpregistration.ErrState), errors.Is(err, mpregistration.ErrTicket), errors.Is(err, mpregistration.ErrInvalid):
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
	case errors.Is(err, mpregistration.ErrPlatform), errors.Is(err, mpregistration.ErrNotReady):
		httpx.ErrorL(c, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, mpregistration.ErrConflict):
		httpx.ErrorL(c, http.StatusConflict, err.Error())
	case errors.Is(err, adminsession.ErrNoSession), errors.Is(err, usersession.ErrNoSession):
		httpx.ErrorS(c, httpx.SubNotLoggedIn, "登录已失效")
	case errors.Is(err, tenant.ErrForbidden), errors.Is(err, authorizer.ErrRegistrationScope):
		httpx.ErrorS(c, httpx.SubForbidden, "无权办理小程序注册")
	case errors.Is(err, tenant.ErrDisabled):
		httpx.ErrorS(c, httpx.SubTenantDisabled, "工作空间已停用")
	default:
		httpx.Fail(c, http.StatusInternalServerError, "办理小程序注册失败", err)
	}
}

func (h RegistrationHTTP) Sources(c *gin.Context) {
	items, err := h.Service.ListSources(c.Request.Context(), h.Actor(c).TenantID)
	if err != nil {
		registrationError(c, err)
		return
	}
	httpx.OK(c, gin.H{"items": items})
}

func (h RegistrationHTTP) List(c *gin.Context) {
	var query struct {
		Limit   int    `form:"limit,default=10" binding:"min=1,max=100"`
		Offset  int    `form:"offset" binding:"min=0"`
		Kind    string `form:"kind" binding:"omitempty,oneof=official personal enterprise"`
		Status  string `form:"status" binding:"omitempty,oneof=awaiting_confirmation processing succeeded partial failed expired cancelled unknown authorize_existing contact_platform"`
		Keyword string `form:"keyword" binding:"max=128"`
	}
	if c.ShouldBindQuery(&query) != nil {
		httpx.ErrorL(c, 400, "分页或筛选参数无效")
		return
	}
	filter := mpregistration.Filter{Kind: query.Kind, Status: query.Status, Keyword: strings.TrimSpace(query.Keyword), Limit: query.Limit, Offset: query.Offset}
	items, total, err := h.Service.Search(c.Request.Context(), h.Actor(c), filter)
	if err != nil {
		registrationError(c, err)
		return
	}
	httpx.OK(c, gin.H{"items": items, "total": total})
}

func (h RegistrationHTTP) Get(c *gin.Context) {
	id, ok := positiveParam(c, "attempt_id")
	if !ok {
		return
	}
	ctx, actor := c.Request.Context(), h.Actor(c)
	result, err := h.Service.Get(ctx, actor, id)
	if err == nil && result.Kind == mpregistration.Official && result.Status == mpregistration.Awaiting {
		result.CanResume, err = h.Bridge.Ready(ctx, actor, id)
	}
	if err != nil {
		registrationError(c, err)
		return
	}
	httpx.OK(c, result)
}

func (h RegistrationHTTP) Latest(c *gin.Context) {
	result, err := h.Service.Latest(c.Request.Context(), h.Actor(c))
	if err != nil {
		registrationError(c, err)
		return
	}
	httpx.OK(c, result)
}

func (h RegistrationHTTP) Start(c *gin.Context) {
	var body struct {
		mpregistration.DirectInput
		SourceAppID          string `json:"source_appid"`
		AcknowledgeAttemptID int64  `json:"acknowledge_attempt_id,string"`
	}
	if c.ContentType() != "application/json" || c.ShouldBindJSON(&body) != nil {
		httpx.ErrorL(c, 400, "注册参数无效")
		return
	}
	ctx, actor := c.Request.Context(), h.Actor(c)
	var result mpregistration.StartResult
	var err error
	switch body.Kind {
	case mpregistration.Enterprise, mpregistration.Personal:
		result, err = h.Service.StartDirect(ctx, actor, body.DirectInput)
	case "", mpregistration.Official:
		if body.SourceAppID == "" || body.AcknowledgeAttemptID < 0 {
			registrationError(c, mpregistration.ErrInvalid)
			return
		}
		result, err = h.startOfficial(ctx, actor, body.SourceAppID, body.AcknowledgeAttemptID)
	default:
		err = mpregistration.ErrInvalid
	}
	if err != nil {
		registrationError(c, err)
		return
	}
	if result.Attempt != nil {
		auditRegistration(c, actor, *result.Attempt)
	} else if result.Conflict != nil {
		oplog.SetTarget(c, oplog.Target{TenantID: &actor.TenantID})
		oplog.SetDetail(c, map[string]any{"status": result.Conflict.Kind, "attempt_id": strconv.FormatInt(result.Conflict.AttemptID, 10)})
	}
	httpx.OK(c, result)
}

// Both clients use the configured console. Ignore the legacy return_origin.
func (h RegistrationHTTP) startOfficial(ctx context.Context, actor mpregistration.Actor, appID string, ack int64) (mpregistration.StartResult, error) {
	origin, err := h.Bridge.Console(ctx)
	if err != nil {
		return mpregistration.StartResult{}, err
	}
	result, err := h.Service.Start(ctx, actor, appID, origin, ack)
	if err != nil || result.Conflict != nil {
		return result, err
	}
	result.URL, err = h.Bridge.Prepare(ctx, actor, origin, result)
	if err != nil {
		// No launch link was delivered. Release the source even on disconnect.
		work, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, cancelErr := h.Service.Cancel(work, actor, result.Attempt.ID); cancelErr != nil {
			return mpregistration.StartResult{}, cancelErr
		}
		return mpregistration.StartResult{}, err
	}
	return result, nil
}

func (h RegistrationHTTP) Resume(c *gin.Context) {
	id, ok := positiveParam(c, "attempt_id")
	if !ok {
		return
	}
	actor := h.Actor(c)
	// Taking a receipt is irreversible. Keep the confirmation alive if the
	// polling window closes before the service acquires the attempt.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 45*time.Second)
	defer cancel()
	state, ticket, err := h.Bridge.Take(ctx, actor, id)
	if err != nil {
		registrationError(c, err)
		return
	}
	h.confirm(ctx, c, actor, id, state, ticket)
}

func (h RegistrationHTTP) Confirm(c *gin.Context) {
	id, ok := positiveParam(c, "attempt_id")
	if !ok {
		return
	}
	var body struct {
		State  string `json:"state"`
		Ticket string `json:"ticket"`
	}
	if c.ContentType() != "application/json" || c.ShouldBindJSON(&body) != nil {
		httpx.ErrorL(c, 400, "确认参数无效")
		return
	}
	h.confirm(c.Request.Context(), c, h.Actor(c), id, body.State, body.Ticket)
}

func (h RegistrationHTTP) confirm(ctx context.Context, c *gin.Context, actor mpregistration.Actor, id int64, state, ticket string) {
	result, err := h.Service.Confirm(ctx, actor, id, state, ticket, httpx.RequestID(c), func(ctx context.Context) error { return h.Recheck(ctx, c, actor) })
	registrationResult(c, actor, result, err)
}

func (h RegistrationHTTP) Cancel(c *gin.Context) {
	id, ok := positiveParam(c, "attempt_id")
	if !ok {
		return
	}
	actor := h.Actor(c)
	result, err := h.Service.Cancel(c.Request.Context(), actor, id)
	registrationResult(c, actor, result, err)
}

func (h RegistrationHTTP) Refresh(c *gin.Context) {
	id, ok := positiveParam(c, "attempt_id")
	if !ok {
		return
	}
	actor := h.Actor(c)
	result, err := h.Service.Refresh(c.Request.Context(), actor, id)
	registrationResult(c, actor, result, err)
}

func (h RegistrationHTTP) Resolve(c *gin.Context) {
	id, ok := positiveParam(c, "attempt_id")
	if !ok {
		return
	}
	var in mpregistration.Resolution
	if c.ContentType() != "application/json" || c.ShouldBindJSON(&in) != nil || in.Created == nil || strings.TrimSpace(in.Evidence) == "" {
		httpx.ErrorL(c, 400, "请填写核实结果与依据")
		return
	}
	actor := h.Actor(c)
	result, err := h.Service.Resolve(c.Request.Context(), actor, id, in)
	registrationResult(c, actor, result, err)
}

func registrationResult(c *gin.Context, actor mpregistration.Actor, result mpregistration.Attempt, err error) {
	if err != nil {
		registrationError(c, err)
		return
	}
	auditRegistration(c, actor, result)
	httpx.OK(c, result)
}

func auditRegistration(c *gin.Context, actor mpregistration.Actor, result mpregistration.Attempt) {
	oplog.SetTarget(c, oplog.Target{TenantID: &actor.TenantID, AppID: result.SourceAppID})
	oplog.SetDetail(c, map[string]any{"status": result.Status, "attempt_id": strconv.FormatInt(result.ID, 10), "appid": result.AppID})
}
