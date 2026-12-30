package projectmcp

import (
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

func TestKeyPolicyMCP(t *testing.T) {
	a := access{role: tenantperm.RoleAdmin, keys: []tenantperm.Key{tenantperm.AccessKeyManage}, token: project.Token{Grants: []string{"key.read"}, AppIDs: []string{"wxA"}}, accounts: []target{{AppID: "wxA"}}}
	if !ValidToken(a.token) {
		t.Fatal("key.read must accept account scope")
	}
	for _, g := range []string{"key.bind", "key.policy"} {
		if ValidToken(project.Token{Grants: []string{g}, AllAppIDs: true}) {
			t.Fatal("missing key.read", g)
		}
	}
	if ValidToken(project.Token{Grants: a.token.Grants}) {
		t.Fatal("missing account scope")
	}
	for _, name := range []string{"list_key_policies", "list_access_keys", "get_key_permissions", "preview_key_change"} {
		if !a.visible(name) {
			t.Error("missing read tool", name)
		}
	}
	for _, name := range []string{"patch_key_bindings", "create_key_policy", "update_key_policy", "get_mcp_operation_result"} {
		if a.visible(name) {
			t.Error("unexpected write tool", name)
		}
	}
	a.token.Grants = append(a.token.Grants, "key.policy", "key.bind")
	if !a.visible("patch_key_bindings") || !a.visible("create_key_policy") || !a.visible("update_key_policy") || !a.visible("get_mcp_operation_result") {
		t.Fatal("missing write tool")
	}
	a.keys = nil
	if a.visible("patch_key_bindings") || a.visible("list_access_keys") {
		t.Fatal("lost management right")
	}
	a.role = tenantperm.RoleOwner
	a.accounts = nil
	if a.visible("patch_key_bindings") || a.visible("list_access_keys") {
		t.Fatal("lost account")
	}
}
