package userapi

import (
	"context"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpregistration"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
)

type registrationProbe struct {
	RegistrationService
	calls int
}

func (p *registrationProbe) Confirm(ctx context.Context, actor mpregistration.Actor, id int64, state, ticket, requestID string, recheck func(context.Context) error) (mpregistration.Attempt, error) {
	p.calls++
	if err := recheck(ctx); err != nil {
		return mpregistration.Attempt{}, err
	}
	if id != 8 || actor.TenantID != 1 || actor.AccountID == 0 || state != "state" || ticket != "ticket" {
		return mpregistration.Attempt{}, mpregistration.ErrState
	}
	return mpregistration.Attempt{ID: id, Status: mpregistration.Partial, AppID: "wxnew", SourceAppID: "wxsource"}, nil
}

func TestRegistrationConfirmScope(t *testing.T) {
	f := newFixture(t)
	f.router = gin.New()
	scopes := &scopeData{role: tenantperm.RoleOwner, status: tenant.StatusActive}
	probe := &registrationProbe{}
	New(Deps{Accounts: f.accounts, SMS: f.codes, Cache: f.cache, Sessions: usersession.NewStore(f.cache),
		Management: scopes, Registration: probe, Oplog: f.logs}).Register(f.router.Group("/api/v1"))
	sid := f.loginSMS(t)
	const confirm = "/tenants/1/mini-program-registrations/8/confirm"
	const body = `{"state":"state","ticket":"ticket"}`
	denied, _ := f.request(t, "POST", confirm, body, nil)
	if denied.SubCode != 40101 {
		t.Fatal(denied)
	}
	scopes.role = tenantperm.RoleUser
	denied, _ = f.request(t, "POST", confirm, body, sid)
	if denied.SubCode != 40301 {
		t.Fatal(denied)
	}
	scopes.role, scopes.status = tenantperm.RoleOwner, tenant.StatusDisabled
	denied, _ = f.request(t, "POST", confirm, body, sid)
	if denied.SubCode != 40302 || probe.calls != 0 {
		t.Fatal(denied, probe.calls)
	}
	scopes.status = tenant.StatusActive
	accepted, _ := f.request(t, "POST", confirm, body, sid)
	if accepted.Code != 200 || probe.calls != 1 {
		t.Fatal(accepted, probe.calls)
	}
	audit := f.logs.rows[len(f.logs.rows)-1]
	if audit.Action != "mp.registration.confirm" || audit.Target.AppID != "wxsource" ||
		audit.Detail["status"] != mpregistration.Partial || audit.Detail["attempt_id"] != "8" {
		t.Fatalf("registration audit: %+v", audit)
	}
}
