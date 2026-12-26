package tenantperm_test

import (
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"testing"
)

func TestOpenAccountManage(t *testing.T) {
	p, ok := tenantperm.Lookup("open_account.manage")
	if !ok || p.Ceiling != tenantperm.RoleAdmin || p.DefaultAdmin || p.DefaultUser {
		t.Fatal(p)
	}
}
