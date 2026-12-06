package userapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpregistration"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
)

type RegistrationService interface {
	ListSources(context.Context, int64) ([]mpregistration.Source, error)
	Start(context.Context, mpregistration.Actor, string, string, int64) (mpregistration.StartResult, error)
	List(context.Context, mpregistration.Actor, int, int) ([]mpregistration.Attempt, int64, error)
	Latest(context.Context, mpregistration.Actor) (*mpregistration.Attempt, error)
	Get(context.Context, mpregistration.Actor, int64) (mpregistration.Attempt, error)
	Confirm(context.Context, mpregistration.Actor, int64, string, string, string, func(context.Context) error) (mpregistration.Attempt, error)
	Cancel(context.Context, mpregistration.Actor, int64) (mpregistration.Attempt, error)
}

func (a *API) registerMiniProgramRegistration(g *gin.RouterGroup) {
	const prefix = "/tenants/:tid/mini-program-registrations"
	const perm = tenantperm.AuthorizerAuthorize
	a.reg(g, "GET", "/tenants/:tid/mini-program-registration-sources", perm, "", a.registrationSources)
	a.reg(g, "POST", prefix, perm, "mp.registration.start", a.registrationStart)
	a.reg(g, "GET", prefix, perm, "", a.registrationList)
	a.reg(g, "GET", prefix+"/latest", perm, "", a.registrationLatest)
	a.reg(g, "GET", prefix+"/:attempt_id", perm, "", a.registrationGet)
	a.reg(g, "POST", prefix+"/:attempt_id/confirm", perm, "mp.registration.confirm", a.registrationConfirm)
	a.reg(g, "POST", prefix+"/:attempt_id/cancel", perm, "mp.registration.cancel", a.registrationCancel)
}

func registrationActor(c *gin.Context) mpregistration.Actor {
	return mpregistration.Actor{TenantID: currentMembership(c).Tenant.ID, AccountID: currentUser(c).ID, SessionVersion: currentUser(c).SessionVersion}
}

func registrationID(c *gin.Context) (int64, bool) {
	id, ok := positiveID(c.Param("attempt_id"))
	if !ok {
		httpx.ErrorS(c, httpx.SubNotFound, mpregistration.ErrNotFound.Error())
	}
	return id, ok
}

func registrationError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, mpregistration.ErrNotFound):
		httpx.ErrorS(c, httpx.SubNotFound, err.Error())
	case errors.Is(err, mpregistration.ErrSource):
		httpx.ErrorL(c, http.StatusUnprocessableEntity, err.Error())
	case errors.Is(err, mpregistration.ErrOrigin),
		errors.Is(err, mpregistration.ErrState), errors.Is(err, mpregistration.ErrTicket):
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
	case errors.Is(err, mpregistration.ErrPlatform):
		httpx.ErrorL(c, http.StatusServiceUnavailable, err.Error())
	default:
		fail(c, err)
	}
}

func (a *API) registrationSources(c *gin.Context) {
	items, err := a.deps.Registration.ListSources(c.Request.Context(), registrationActor(c).TenantID)
	if err != nil {
		registrationError(c, err)
		return
	}
	httpx.OK(c, gin.H{"items": items})
}

func (a *API) registrationStart(c *gin.Context) {
	var body struct {
		SourceAppID          string `json:"source_appid"`
		ReturnOrigin         string `json:"return_origin"`
		AcknowledgeAttemptID int64  `json:"acknowledge_attempt_id,string"`
	}
	if !bind(c, &body) {
		return
	}
	actor := registrationActor(c)
	result, err := a.deps.Registration.Start(c.Request.Context(), actor, body.SourceAppID, body.ReturnOrigin, body.AcknowledgeAttemptID)
	if err != nil {
		registrationError(c, err)
		return
	}
	if result.Attempt != nil {
		auditRegistration(c, actor, *result.Attempt)
	} else {
		oplog.SetTarget(c, oplog.Target{TenantID: &actor.TenantID, AppID: body.SourceAppID})
		oplog.SetDetail(c, map[string]any{"status": result.Conflict.Kind, "attempt_id": strconv.FormatInt(result.Conflict.AttemptID, 10)})
	}
	httpx.OK(c, result)
}

func (a *API) registrationLatest(c *gin.Context) {
	result, err := a.deps.Registration.Latest(c.Request.Context(), registrationActor(c))
	if err != nil {
		registrationError(c, err)
		return
	}
	httpx.OK(c, result)
}

func (a *API) registrationList(c *gin.Context) {
	var query struct {
		Limit  int `form:"limit,default=10" binding:"min=1,max=100"`
		Offset int `form:"offset" binding:"min=0"`
	}
	if err := c.ShouldBindQuery(&query); err != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "分页参数无效")
		return
	}
	items, total, err := a.deps.Registration.List(c.Request.Context(), registrationActor(c), query.Limit, query.Offset)
	if err != nil {
		registrationError(c, err)
		return
	}
	httpx.OK(c, gin.H{"items": items, "total": total})
}

func (a *API) registrationGet(c *gin.Context) {
	id, ok := registrationID(c)
	if !ok {
		return
	}
	result, err := a.deps.Registration.Get(c.Request.Context(), registrationActor(c), id)
	if err != nil {
		registrationError(c, err)
		return
	}
	httpx.OK(c, result)
}

func (a *API) registrationConfirm(c *gin.Context) {
	id, ok := registrationID(c)
	if !ok {
		return
	}
	var body struct {
		State  string `json:"state"`
		Ticket string `json:"ticket"`
	}
	if !bind(c, &body) {
		return
	}
	actor := registrationActor(c)
	version := actor.SessionVersion
	result, err := a.deps.Registration.Confirm(c.Request.Context(), actor, id, body.State, body.Ticket, httpx.RequestID(c),
		func(ctx context.Context) error {
			user, err := a.deps.Accounts.GetByID(ctx, actor.AccountID)
			if err != nil {
				return err
			}
			if user.Status != account.StatusActive || user.SessionVersion != version {
				return usersession.ErrNoSession
			}
			request := c.Request
			c.Request = request.WithContext(ctx)
			defer func() { c.Request = request }()
			return a.authorizeTenant(c, actor.TenantID, actor.AccountID, tenantperm.AuthorizerAuthorize, false)
		})
	if err != nil {
		registrationError(c, err)
		return
	}
	auditRegistration(c, actor, result)
	httpx.OK(c, result)
}

func (a *API) registrationCancel(c *gin.Context) {
	id, ok := registrationID(c)
	if !ok {
		return
	}
	actor := registrationActor(c)
	result, err := a.deps.Registration.Cancel(c.Request.Context(), actor, id)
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
