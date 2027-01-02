package projectmcp

import (
	"encoding/json"
	"slices"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

func TestManagementToolPermissions(t *testing.T) {
	a := access{role: tenantperm.RoleOwner, oa: true, token: project.Token{Grants: []string{"project.read", "project.edit", "account.read", "mp.read", "oa.read", "oa.edit", "oa.material", "oa.push", "oa.menu", "oa.records", "team.read"}, AppIDs: []string{"oa", "mp"}, All: true}, accounts: []target{{AppID: "oa", Kind: 1, Status: 1, Funcs: []int{7, 11, 15}, Verified: true, Binding: "11"}, {AppID: "mp", Kind: 2, Status: 1, Binding: "12"}}}
	for _, name := range []string{"create_project", "set_project_authorizers", "assign_project_members", "commit_mp_code", "submit_mp_audit", "release_mp_version", "publish_menu", "publish_article", "mass_send", "create_image_job", "update_auto_reply", "invite_member", "run_writing_assistant", "get_mcp_operation_result"} {
		if a.visible(name) {
			t.Fatalf("old token gained %s", name)
		}
	}
	a.token.Grants = append(a.token.Grants, "project.create", "mp.audit", "oa.wechat", "oa.publish")
	if !a.visible("create_project") || !a.visible("publish_article") || !a.visible("submit_mp_audit") || a.visible("mass_send") || a.visible("release_mp_version") {
		t.Fatal("explicit grant failed")
	}
	if a.allowed("submit_mp_audit", a.accounts[0]) || a.allowed("publish_article", a.accounts[1]) {
		t.Fatal("wrong account")
	}
	if a.authorizeArgs("submit_mp_audit", a.accounts[1], json.RawMessage(`{"appid":"mp","auto_release":true}`)) == nil {
		t.Fatal("implicit auto release")
	}
	a.role = tenantperm.RoleUser
	if a.visible("create_project") || a.visible("publish_article") || a.visible("submit_mp_audit") {
		t.Fatal("revoked role")
	}
	a.keys = []tenantperm.Key{tenantperm.MPAudit}
	if !a.visible("submit_mp_audit") {
		t.Fatal("missing audit")
	}
}
func TestApprovalActionSet(t *testing.T) {
	for _, name := range []string{"commit_mp_code", "revert_mp_version", "submit_mp_audit", "release_mp_version", "set_mp_auto_release", "publish_article", "mass_send", "manage_mass_job", "create_image_job", "publish_menu", "update_auto_reply", "run_writing_assistant"} {
		if !slices.Contains(approvalTools, name) || grantFor(name) == "" {
			t.Error(name)
		}
	}
}

func TestMPDirectPermissions(t *testing.T) {
	a := access{role: tenantperm.RoleOwner, token: project.Token{AppIDs: []string{"wx"}, Grants: []string{"mp.commit"}}, accounts: []target{{AppID: "wx", Kind: 2, Status: 1}}}
	if a.visible("list_mp_drafts") || !a.visible("get_mcp_operation_result") {
		t.Fatal("old token changed")
	}
	for _, grants := range [][]string{{"mp.direct"}, {"mp.release", "mp.direct"}, {"mp.draft"}} {
		if ValidToken(project.Token{AppIDs: a.token.AppIDs, Grants: grants}) {
			t.Fatal(grants)
		}
	}
	a.token.Grants = []string{"mp.commit", "mp.audit", "mp.auto_release", "mp.direct", "mp.draft"}
	if !ValidToken(a.token) || a.visible("get_mcp_operation_result") || a.visible("list_mp_drafts") {
		t.Fatal("direct token or developer mode")
	}
	a.developer = true
	for _, name := range []string{"commit_mp_code", "import_and_commit_mp_code", "submit_mp_audit", "set_mp_auto_release"} {
		if !a.visible(name) || !a.direct(name) {
			t.Error(name)
		}
	}
	if a.direct("release_mp_version") || a.direct("revert_mp_version") || !a.visible("list_mp_drafts") {
		t.Fatal("grant scope")
	}
	a.role = tenantperm.RoleUser
	if a.visible("list_mp_drafts") || a.visible("import_and_commit_mp_code") {
		t.Fatal("revoked member permission")
	}
	a.role = tenantperm.RoleOwner
	a.token.Grants = append(a.token.Grants, "mp.release")
	if !a.visible("get_mcp_operation_result") {
		t.Fatal("release still needs confirmation")
	}
}
