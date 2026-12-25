package projectmcp

import (
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

func TestToolsFollowLiveGrantAndSameAccount(t *testing.T) {
	a := access{token: project.Token{Grants: []string{"oa.read", "oa.edit", "oa.push", "project.read", "project.edit"}, AppIDs: []string{"a"}}, oa: true, role: tenantperm.RoleUser, keys: []tenantperm.Key{tenantperm.OfficialContentManage}, accounts: []target{{AppID: "a", Kind: 1, Binding: "1", Funcs: []int{7}}, {AppID: "b", Kind: 1, Binding: "1", Funcs: []int{11}}}}
	if !a.visible("update_platform_article") || a.visible("push_platform_draft") || a.visible("list_projects") || a.visible("list_wechat_drafts") {
		t.Fatal("merged unrelated account rights")
	}
	if a.allowed("update_platform_article", a.accounts[1]) {
		t.Fatal("unassigned app")
	}
	a.accounts[0].Funcs = []int{11}
	if !a.visible("push_platform_draft") {
		t.Fatal("missing permitted tool")
	}
	a.keys = nil
	if a.visible("update_platform_article") || a.visible("push_platform_draft") || !a.visible("get_platform_draft") {
		t.Fatal("membership change ignored")
	}
	a.token.Grants = nil
	if a.visible("get_platform_draft") {
		t.Fatal("missing grant")
	}
}
func TestProjectToolsIndependentDelete(t *testing.T) {
	a := access{role: tenantperm.RoleOwner, hasProjects: true, token: project.Token{Grants: []string{"project.read", "project.edit"}}}
	if !a.visible("update_file") || a.visible("delete_file") {
		t.Fatal("edit grants delete")
	}
	a.role = tenantperm.RoleUser
	if a.visible("read_file") {
		t.Fatal("revoked project permission")
	}
}

func TestToolContracts(t *testing.T) {
	for _, names := range actions {
		for _, name := range names {
			if grantFor(name) == "project.read" || grantFor(name) == "project.edit" || grantFor(name) == "project.delete" {
				continue
			}
			if _, ok := extra[name]; !ok {
				t.Error(name)
			}
		}
	}
	if _, err := parseExtra("update_platform_article", []byte(`{"appid":"wx","draft_id":"1","articles":[]}`)); err == nil {
		t.Fatal("whole group accepted")
	}
	if _, err := parseExtra("push_platform_draft", []byte(`{"appid":"wx","draft_id":"1","revision":"2","confirmed":true}`)); err == nil {
		t.Fatal("agent confirmation accepted")
	}
}

func TestConfirmationScope(t *testing.T) {
	ticket := confirmation{TenantID: 1, UserID: 2, TokenID: 3, Version: 4, AppID: "wx", Binding: "5", DraftID: "6", Revision: "7"}
	i := project.Identity{Actor: project.Actor{TenantID: 1, UserID: 2}, Token: project.Token{ID: 3, Version: 4}}
	if !ticket.matches(i, "wx", "5", "6", "7") || ticket.matches(i, "wx", "5", "6", "8") || ticket.matches(i, "wx", "4", "6", "7") {
		t.Fatal("invalid target matching")
	}
	i.Version++
	if ticket.matches(i, "wx", "5", "6", "7") {
		t.Fatal("old confirmation retained after changing token")
	}
}

func TestWorkspaceAndWechatRequirements(t *testing.T) {
	a := access{token: project.Token{Grants: []string{"account.read", "team.read", "oa.menu", "oa.read", "oa.edit"}, AppIDs: []string{"wx"}}, oa: true, role: tenantperm.RoleUser, accounts: []target{{AppID: "wx", Kind: 1, Binding: "1", Funcs: []int{7}}}}
	if a.visible("get_dispatch_config") || a.visible("get_live_menu") || a.visible("compare_menu") {
		t.Fatal("missing role or WeChat permission")
	}
	if !a.visible("get_menu_drafts") || !a.visible("list_members") || !a.visible("list_roles") {
		t.Fatal("missing authorized member tools")
	}
	a.keys = []tenantperm.Key{tenantperm.DispatchManage}
	a.accounts[0].Funcs = []int{15}
	if !a.visible("get_dispatch_config") || !a.visible("compare_menu") {
		t.Fatal("granted tool missing")
	}
}

func TestValidateTokenScopes(t *testing.T) {
	for _, v := range []project.Token{{Grants: []string{"oa.edit"}, AppIDs: []string{"wx"}}, {Grants: []string{"oa.read"}}, {Grants: []string{"oa.read"}, AppIDs: []string{""}}, {Grants: []string{"project.delete"}}, {Grants: []string{"unknown"}}} {
		if ValidToken(v) {
			t.Fatal(v)
		}
	}
}

func TestExpiredMPAuthorizationOnlyAllowsLocalHistory(t *testing.T) {
	a := access{token: project.Token{Grants: []string{"mp.read"}, AppIDs: []string{"wx"}}, role: tenantperm.RoleOwner, accounts: []target{{AppID: "wx", Kind: 2, Status: 0}}}
	if a.visible("get_mp_privacy") || a.visible("get_mp_categories") || !a.visible("list_mp_audits") {
		t.Fatal("incorrect live operations for revoked authorizer")
	}
	a.accounts[0].Status = 1
	if !a.visible("get_mp_privacy") || !a.visible("get_mp_categories") {
		t.Fatal("active account unavailable")
	}
}

func TestAllAppIDsRequireExplicitOptIn(t *testing.T) {
	k := project.Token{Grants: []string{"oa.read"}, AllAppIDs: true}
	if !ValidToken(k) {
		t.Fatal("all accounts requires no explicit list")
	}
	k.AppIDs = []string{"wxA"}
	if ValidToken(k) {
		t.Fatal("conflicting scopes")
	}
	k.AllAppIDs = false
	if !ValidToken(k) {
		t.Fatal("existing explicit account")
	}
	k.AppIDs = []string{"*"}
	if ValidToken(k) {
		t.Fatal("raw wildcard in explicit list")
	}
	k.All = true
	k.AppIDs = nil
	if ValidToken(k) {
		t.Fatal("project scope expanded to accounts")
	}
}
