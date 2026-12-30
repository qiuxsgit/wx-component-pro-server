package adminapi_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpregistration"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
)

type platformRegistrations struct {
	adminapi.RegistrationService
	actor      mpregistration.Actor
	input      mpregistration.DirectInput
	resolution mpregistration.Resolution
}

func (p *platformRegistrations) StartDirect(_ context.Context, actor mpregistration.Actor, in mpregistration.DirectInput) (mpregistration.StartResult, error) {
	p.actor, p.input = actor, in
	return mpregistration.StartResult{Attempt: &mpregistration.Attempt{ID: 11}}, nil
}
func (p *platformRegistrations) Resolve(_ context.Context, actor mpregistration.Actor, id int64, in mpregistration.Resolution) (mpregistration.Attempt, error) {
	p.actor, p.resolution = actor, in
	return mpregistration.Attempt{ID: id}, nil
}

func TestRegistrationPlatform(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // sqlmock
	user := &filingUsers{fakeUsers: &fakeUsers{}, version: 4}
	sessions := adminsession.NewStore(cache.NewLocal(), "test:admin-registration:", adminsession.TTLAdmin)
	sid, err := sessions.CreateAdmin(t.Context(), 7, 4)
	if err != nil {
		t.Fatal(err)
	}
	cookie := &http.Cookie{Name: adminsession.CookieAdmin, Value: sid}
	probe := &platformRegistrations{}
	r := gin.New()
	adminapi.New(adminapi.Deps{Registry: &fakeRegistry{initialized: true}, Users: user, AdminSession: sessions, Tenants: tenant.NewRepository(db, nil), Registration: probe}).Register(r.Group("/api/admin/v1"))
	const base = "/api/admin/v1/tenants/9/mini-program-registrations"
	if e := decode(t, doAnon(r, "GET", base, "")); e.Code != 401 {
		t.Fatal(e)
	}
	access := func(status tenant.Status, path, body string) envelope {
		rows := sqlmock.NewRows(strings.Fields("id name owner creator status created updated identifier remark dev")).AddRow(9, "tenant", 1, nil, status, time.Now(), time.Now(), "ws", "", false)
		m.ExpectQuery("FROM tenant t").WithArgs(9, tenant.StatusDeleted).WillReturnRows(rows)
		w := doWithCookie(r, "POST", base+path, body, cookie)
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("cacheable")
		}
		return decode(t, w)
	}
	const input = `{"kind":"personal","wxuser":"myuser","tenant_id":"1","account_id":"10"}`
	if e := access(tenant.StatusDisabled, "", input); e.Code != 403 || probe.actor.AccountID != 0 {
		t.Fatal(e)
	}
	want := mpregistration.Actor{Platform: true, TenantID: 9, AccountID: 7, SessionVersion: 4}
	if e := access(tenant.StatusActive, "", input); e.Code != 200 || probe.actor != want || probe.input.WXUser != "myuser" || strings.Contains(string(e.Data), "myuser") {
		t.Fatal(e, probe)
	}
	if e := access(tenant.StatusActive, "/11/resolve", `{"created":false,"evidence":"checked"}`); e.Code != 200 || probe.actor != want || probe.resolution.Created == nil || *probe.resolution.Created || probe.resolution.Evidence != "checked" {
		t.Fatal(e, probe)
	}
	if err = m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
