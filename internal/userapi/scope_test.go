package userapi

import (
	"slices"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

func TestRegistrationRejectsUnknownPermission(t *testing.T) {
	for _, perm := range []tenantperm.Key{"", "invalid"} {
		t.Run(string(perm), func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("expected registration to panic")
				}
			}()
			New(Deps{}).reg(gin.New().Group(""), "GET", "/tenants/:tid", perm, "", func(*gin.Context) {})
		})
	}
}

func TestTenantRoutesRequireLogin(t *testing.T) {
	f := newFixture(t)
	for _, path := range []string{"/invitations", "/tenants/1", "/tenants/bad/members", "/tenants/1/permission-catalog", "/tenants/1/oplog",
		"/tenants/1/ai-credits/balance", "/tenants/1/ai-credits/ledger"} {
		res, _ := f.request(t, "GET", path, "", nil)
		if res.SubCode != 40101 {
			t.Fatalf("%s: %+v", path, res)
		}
	}
}

func TestAccountRouteMetadata(t *testing.T) {
	a := New(Deps{})
	a.Register(gin.New().Group(""))
	for _, want := range []routeSpec{
		{"POST", "/tenants/:tid/authorizers/:appid/users/list", "mp.users.view", "mp.users.view"},
		{"GET", "/tenants/:tid/access-keys", "access_key.manage", ""},
		{"POST", "/tenants/:tid/access-keys", "access_key.manage", "access_key.create"},
		{"PUT", "/tenants/:tid/access-keys/:id", "access_key.manage", "access_key.update"},
		{"POST", "/tenants/:tid/access-keys/:id/revoke", "access_key.manage", "access_key.revoke"},
		{"GET", "/auth/captcha", PermCustom, ""},
		{"POST", "/auth/sms-code", PermCustom, skipAuthAudit},
		{"POST", "/auth/login/sms", PermCustom, skipAuthAudit},
		{"POST", "/auth/login/password", PermCustom, skipAuthAudit},
		{"POST", "/auth/password", PermCustom, "account.password"},
		{"POST", "/auth/logout", PermMember, skipAuthAudit},
		{"GET", "/auth/me", PermMember, ""},
		{"GET", "/tenants", PermMember, ""},
		{"POST", "/tenants", PermMember, "tenant.create"},
	} {
		if !slices.Contains(a.routes, want) {
			t.Errorf("missing registration %+v", want)
		}
	}
	f := newFixture(t)
	res, _ := f.request(t, "POST", "/auth/logout", "", nil)
	if res.SubCode != 40101 || len(f.logs.rows) != 0 {
		t.Fatalf("anonymous logout %+v, audit %+v", res, f.logs.rows)
	}
}

func TestTenantWriteCannotSkipAudit(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("tenant write accepted an audit exemption")
		}
	}()
	New(Deps{}).reg(gin.New().Group(""), "PATCH", "/tenants/:tid", tenantperm.TenantUpdate, skipAuthAudit, func(*gin.Context) {})
}
