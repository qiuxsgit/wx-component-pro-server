package userapi

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpregistration"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
)

type registrationProbe struct {
	RegistrationService
	calls         int
	listActor     mpregistration.Actor
	limit, offset int
}

func (p *registrationProbe) List(_ context.Context, actor mpregistration.Actor, limit, offset int) ([]mpregistration.Attempt, int64, error) {
	p.listActor, p.limit, p.offset = actor, limit, offset
	return []mpregistration.Attempt{{ID: 9007199254740993}}, 12, nil
}

func TestRegistrationListScopeAndPagination(t *testing.T) {
	f := newFixture(t)
	f.router = gin.New()
	scopes := &scopeData{role: tenantperm.RoleOwner, status: tenant.StatusActive}
	probe := &registrationProbe{}
	New(Deps{Accounts: f.accounts, SMS: f.codes, Cache: f.cache, Sessions: usersession.NewStore(f.cache),
		Management: scopes, Registration: probe, Oplog: f.logs}).Register(f.router.Group("/api/v1"))
	sid := f.loginSMS(t)
	const path = "/tenants/1/mini-program-registrations"
	denied, _ := f.request(t, "GET", path, "", nil)
	if denied.SubCode != 40101 {
		t.Fatalf("signed out: %+v", denied)
	}
	scopes.role = tenantperm.RoleUser
	denied, _ = f.request(t, "GET", path, "", sid)
	if denied.SubCode != 40301 {
		t.Fatalf("missing permission: %+v", denied)
	}
	scopes.role = tenantperm.RoleOwner
	for _, query := range []string{"?limit=0", "?limit=101", "?offset=-1", "?offset=no"} {
		bad, _ := f.request(t, "GET", path+query, "", sid)
		if bad.Code != 400 || probe.listActor.AccountID != 0 {
			t.Fatalf("bad pagination %q: %+v, actor=%+v", query, bad, probe.listActor)
		}
	}
	accepted, _ := f.request(t, "GET", path, "", sid)
	if accepted.Code != 200 || probe.limit != 10 || probe.offset != 0 {
		t.Fatalf("default page: %+v, %d/%d", accepted, probe.limit, probe.offset)
	}
	accepted, _ = f.request(t, "GET", path+"?limit=2&offset=10", "", sid)
	if accepted.Code != 200 || probe.listActor.TenantID != 1 || probe.listActor.AccountID == 0 || probe.limit != 2 || probe.offset != 10 {
		t.Fatalf("explicit page: %+v, actor=%+v, %d/%d", accepted, probe.listActor, probe.limit, probe.offset)
	}
	var page struct {
		Items []struct{ ID string } `json:"items"`
		Total int                   `json:"total"`
	}
	if err := json.Unmarshal(accepted.Data, &page); err != nil || page.Total != 12 || len(page.Items) != 1 || page.Items[0].ID != "9007199254740993" {
		t.Fatalf("page=%+v err=%v", page, err)
	}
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
