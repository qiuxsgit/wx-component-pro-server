package userapi

import (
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
	for _, path := range []string{"/invitations", "/tenants/1", "/tenants/bad/members", "/tenants/1/permission-catalog", "/tenants/1/oplog"} {
		res, _ := f.request(t, "GET", path, "", nil)
		if res.SubCode != 40101 {
			t.Fatalf("%s: %+v", path, res)
		}
	}
}
