package projectmcp

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

type target struct {
	AppID          string `json:"appid"`
	Name           string `json:"name"`
	Kind           int    `json:"account_type"`
	Status         int    `json:"auth_status"`
	ServiceAccount bool   `json:"service_account"`
	Verified       bool   `json:"verified"`
	Funcs          []int  `json:"func_ids"`
	Binding        string `json:"-"`
}
type access struct {
	token           project.Token
	role            tenantperm.Role
	keys            []tenantperm.Key
	accounts        []target
	hasProjects, oa bool
	developer       bool
	agency          bool
}

// Grants refer to business actions. The server, never the caller, maps them to tools.
var actions = map[string][]string{
	"key.read":         {"list_key_policies", "list_access_keys", "get_key_permissions", "preview_key_change"},
	"key.policy":       {"create_key_policy", "update_key_policy"},
	"key.bind":         {"patch_key_bindings"},
	mpStats:            {"get_mp_analytics", "get_mp_traffic_sources", "get_mp_retention", "get_mp_pages", "get_mp_portrait"},
	oaStats:            {"get_oa_analytics", "get_oa_read_sources"},
	adStats:            {"get_ad_revenue", "get_ad_units", "get_ad_settlements"},
	projectFilter:      {syncStatus},
	"project.create":   {"create_project"},
	"project.manage":   {"update_project"},
	"project.link":     {"set_project_authorizers"},
	"project.assign":   {"assign_project_members"},
	"team.invite":      {"invite_member"},
	"account.refresh":  {"refresh_authorizer_profile"},
	"account.dispatch": {"update_dispatch_config"},
	"mp.qrcode":        {"get_mp_trial_qrcode"},
	"mp.commit":        {"commit_mp_code"},
	"mp.draft":         {"list_mp_drafts", "import_and_commit_mp_code"},
	"mp.direct":        {},
	"mp.audit":         {"submit_mp_audit"},
	"mp.auto_release":  {"set_mp_auto_release"},
	"mp.release":       {"release_mp_version"},
	"mp.revert":        {"revert_mp_version"},
	"oa.asset":         {"prepare_draft_asset", "confirm_draft_asset"},
	"oa.cover":         {"set_draft_cover"},
	"oa.insert":        {"insert_article_image"},
	"oa.image":         {"quote_image_generation", "create_image_job", "get_image_job"},
	"oa.writing":       {"run_writing_assistant"},
	"oa.fans":          {"get_fan_summary", "list_fan_tags", "get_fan_sync_status"},
	"oa.menu_edit":     {"save_menu_draft"},
	"oa.reply_edit":    {"update_auto_reply"},
	"oa.menu_publish":  {"publish_menu"},
	"oa.publish":       {"publish_article"},
	"oa.mass":          {"estimate_mass_audience", "mass_send"},
	"oa.jobs":          {"manage_publish_job"},
	"oa.mass_jobs":     {"manage_mass_job"},
	"project.read":     {"list_projects", "read_project_profile", "list_files", "read_file"},
	"project.detail":   {"get_project"},
	"project.edit":     {"update_project_profile", "create_file", "update_file"},
	"project.delete":   {"delete_file"},
	"workspace.read":   {"get_workspace", "get_my_permissions"},
	"team.read":        {"list_members", "list_roles", "get_member_permissions"},
	"account.read":     {"list_authorizers", "get_authorizer", "get_authorizer_permissions", "diagnose_authorizer", "get_dispatch_config"},
	"mp.read":          {"get_mp_version_status", "list_mp_versions", "list_mp_audits", "get_mp_categories", "get_mp_privacy", "list_templates"},
	"credits.read":     {"get_credit_balance", "list_credit_ledger"},
	"logs.read":        {"list_operation_logs"},
	"oa.read":          {"get_oa_capabilities", "list_platform_drafts", "get_platform_draft", "get_draft_push_status", "check_platform_draft"},
	"oa.create":        {"create_platform_draft", "copy_platform_draft", "import_wechat_draft"},
	"oa.add":           {"add_platform_article"},
	"oa.edit":          {"update_platform_article"},
	"oa.wechat":        {"list_wechat_drafts", "get_wechat_draft"},
	"oa.push":          {"push_platform_draft"},
	"oa.material":      {"list_materials", "get_material"},
	"oa.records":       {"list_publish_jobs", "get_publish_job", "list_published_articles", "get_published_article"},
	"oa.analytics":     {"get_analytics_report", "get_article_analytics", "get_mass_analytics"},
	"oa.menu":          {"get_live_menu", "get_menu_drafts", "compare_menu"},
	"oa.reply":         {"get_auto_reply", "test_auto_reply"},
}

func grantFor(name string) string {
	for grant, names := range actions {
		if slices.Contains(names, name) {
			return grant
		}
	}
	return ""
}

func ValidToken(t project.Token) bool {
	if t.Grants == nil || t.AllAppIDs && len(t.AppIDs) > 0 {
		return false
	}
	for _, app := range t.AppIDs {
		if app == "*" || strings.TrimSpace(app) == "" || len(app) > 32 {
			return false
		}
	}
	if slices.Contains(t.Grants, projectFilter) && !slices.ContainsFunc(domains, func(g string) bool { return slices.Contains(t.Grants, g) }) {
		return false
	}
	needsAccounts := false
	for _, g := range t.Grants {
		if g == "mp.direct" && !slices.Contains(t.Grants, "mp.commit") && !slices.Contains(t.Grants, "mp.audit") && !slices.Contains(t.Grants, "mp.auto_release") {
			return false
		}
		if _, ok := actions[g]; !ok {
			return false
		}
		for _, key := range prerequisites[g] {
			if !slices.Contains(t.Grants, key) {
				return false
			}
		}
		if strings.HasPrefix(g, "oa.") || strings.HasPrefix(g, "mp.") || strings.HasPrefix(g, "account.") || g == "project.link" || strings.HasPrefix(g, "key.") {
			needsAccounts = true
		}
	}
	return needsAccounts == (t.AllAppIDs || len(t.AppIDs) > 0)
}

func (a access) has(key tenantperm.Key) bool {
	return a.role == tenantperm.RoleOwner || slices.Contains(a.keys, key)
}

// direct changes the confirmation mode only. authorizeArgs still guards the business action.
func (a access) direct(name string) bool {
	return SupportsDirectMP(name) && slices.Contains(a.token.Grants, "mp.direct")
}

// SupportsDirectMP 列出免确认授权覆盖的写工具，手动发布和回退始终单独确认。
func SupportsDirectMP(name string) bool {
	switch name {
	case "commit_mp_code", "import_and_commit_mp_code", "submit_mp_audit", "set_mp_auto_release":
		return true
	}
	return false
}

func (a access) allowed(name string, t target) bool {
	if tool, ok := statTools[name]; ok {
		return tool.allowed(a, name, t)
	}
	if name == "get_mcp_operation_result" {
		return slices.ContainsFunc(approvalTools, func(tool string) bool { return !a.direct(tool) && a.visible(tool) })
	}
	grant := grantFor(name)
	if grant == "" || !slices.Contains(a.token.Grants, grant) {
		return false
	}
	for _, key := range prerequisites[grant] {
		if !slices.Contains(a.token.Grants, key) {
			return false
		}
	}
	switch grant {
	case "key.read", "key.bind", "key.policy":
		if a.role != tenantperm.RoleOwner && (a.role != tenantperm.RoleAdmin || !a.has(tenantperm.AccessKeyManage)) {
			return false
		}
		return slices.ContainsFunc(a.accounts, func(acct target) bool {
			return (t.AppID == "" || acct.AppID == t.AppID) && a.token.AllowsAppID(acct.AppID)
		})
	case "project.create":
		return a.has(tenantperm.ProjectCreate)
	case "project.manage", "project.link", "project.assign":
		if !a.hasProjects || !a.has(tenantperm.ProjectRead) {
			return false
		}
		if grant == "project.assign" {
			return a.has(tenantperm.ProjectAssign)
		}
		return a.has(tenantperm.ProjectEdit) && (grant != "project.link" || a.role != tenantperm.RoleUser && len(a.accounts) > 0)
	case "team.invite":
		return a.has(tenantperm.MemberManage)
	case "project.detail", "project.read", "project.edit", "project.delete":
		return a.hasProjects && a.has(tenantperm.ProjectRead) && (grant == "project.read" || grant == "project.detail" || a.has(tenantperm.ProjectEdit))
	case "logs.read":
		return a.has(tenantperm.OplogView)
	case "workspace.read", "credits.read", "team.read":
		return true
	}
	if !a.token.AllowsAppID(t.AppID) {
		return false
	}
	switch grant {
	case "account.refresh":
		return t.Status == 1 && a.has(tenantperm.AuthorizerAuthorize)
	case "account.dispatch":
		return a.has(tenantperm.DispatchManage)
	case "mp.qrcode", "mp.commit", "mp.draft", "mp.audit", "mp.auto_release", "mp.release", "mp.revert":
		if t.Kind != 2 || t.Status != 1 {
			return false
		}
		switch grant {
		case "mp.qrcode":
			return true
		case "mp.draft":
			return a.developer && a.has(tenantperm.MPCodeCommit)
		case "mp.commit":
			return a.has(tenantperm.MPCodeCommit)
		case "mp.audit":
			return a.has(tenantperm.MPAudit)
		default:
			return a.has(tenantperm.MPRelease)
		}
	}
	if grant == "account.read" {
		return name != "get_dispatch_config" || a.has(tenantperm.DispatchManage)
	}
	if grant == "mp.read" {
		needsWechat := name == "get_mp_privacy" || name == "get_mp_categories"
		return t.Kind == 2 && (!needsWechat || t.Status == 1)
	}
	if !a.oa || t.Kind != 1 || t.Binding == "" {
		return false
	}
	material := len(t.Funcs) == 0 || slices.Contains(t.Funcs, 11) || slices.Contains(t.Funcs, 100)
	switch grant {
	case "oa.edit", "oa.add", "oa.create", "oa.push":
		if !a.has(tenantperm.OfficialContentManage) || !slices.Contains(a.token.Grants, "oa.read") {
			return false
		}
		if name == "import_wechat_draft" {
			return material && slices.Contains(a.token.Grants, "oa.wechat")
		}
		return grant != "oa.push" || material
	case "oa.asset", "oa.image", "oa.cover", "oa.insert", "oa.writing":
		return a.has(tenantperm.OfficialContentManage)
	case "oa.fans":
		return a.has(tenantperm.OfficialFansView)
	case "oa.menu_edit":
		return a.has(tenantperm.OfficialMenuManage)
	case "oa.menu_publish":
		return a.has(tenantperm.OfficialMenuPublish) && slices.Contains(t.Funcs, 15)
	case "oa.reply_edit":
		return a.has(tenantperm.OfficialReplyManage)
	case "oa.publish", "oa.mass", "oa.jobs", "oa.mass_jobs":
		if !t.Verified || !slices.Contains(t.Funcs, 7) || (!material && (name == "publish_article" || name == "mass_send")) {
			return false
		}
		if grant == "oa.mass" || grant == "oa.mass_jobs" {
			return a.has(tenantperm.OfficialMassSend)
		}
		return a.has(tenantperm.OfficialPublish)
	case "oa.wechat", "oa.material":
		return material
	case "oa.menu":
		return name == "get_menu_drafts" || slices.Contains(t.Funcs, 15)
	case "oa.analytics":
		return a.has(tenantperm.OfficialAnalyticsView) && t.Verified && slices.Contains(t.Funcs, 7)
	case "oa.records":
		return !strings.Contains(name, "published") || len(t.Funcs) == 0 || slices.Contains(t.Funcs, 7)
	}
	return true
}
func (a access) visible(name string) bool {
	if a.allowed(name, target{}) {
		return true
	}
	for _, t := range a.accounts {
		if a.allowed(name, t) {
			return true
		}
	}
	return false
}
func (a access) account(app string) (target, bool) {
	for _, t := range a.accounts {
		if t.AppID == app {
			return t, true
		}
	}
	return target{}, false
}

func loadAccess(ctx context.Context, s *project.Store, i project.Identity, oa bool) (access, error) {
	a := access{token: i.Token, oa: oa}
	repo := tenant.NewRepository(s.DB, s.IDs)
	member, err := repo.GetMember(ctx, i.TenantID, i.UserID)
	if err != nil {
		return a, err
	}
	a.role = member.Role
	if slices.Contains(i.Grants, "mp.draft") {
		tn, err := repo.Get(ctx, i.TenantID)
		if err != nil {
			return a, err
		}
		a.developer = tn.DeveloperMode
	}
	if a.role != tenantperm.RoleOwner {
		a.keys, err = repo.RolePermissions(ctx, i.TenantID, a.role)
		if err != nil {
			return a, err
		}
	}
	if slices.Contains(i.Grants, "project.read") && a.has(tenantperm.ProjectRead) {
		a.hasProjects, err = s.HasReadableProject(ctx, i)
		if err != nil {
			return a, err
		}
	}
	if !i.AllAppIDs && len(i.AppIDs) == 0 {
		return a, nil
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT a.appid,a.nick_name,a.account_type,a.auth_status,a.func_ids,a.service_type=2,
 COALESCE(JSON_UNQUOTE(JSON_EXTRACT(a.raw_info,'$.verify_type_info.id'))='0',0),
 CASE WHEN a.auth_status=1 AND (a.unauthorized_at IS NULL OR a.tenant_bound_at>=a.unauthorized_at) THEN a.tenant_bound_at END
 FROM authorizer a WHERE a.tenant_id=? AND (?<>3 OR EXISTS (SELECT 1 FROM member_authorizer ma WHERE ma.tenant_id=a.tenant_id AND ma.account_id=? AND ma.authorizer_appid=a.appid)) ORDER BY a.appid`, i.TenantID, a.role, i.UserID)
	if err != nil {
		return a, err
	}
	defer rows.Close() //nolint:errcheck // read only
	for rows.Next() {
		var t target
		var funcs []byte
		var bound *time.Time
		if err = rows.Scan(&t.AppID, &t.Name, &t.Kind, &t.Status, &funcs, &t.ServiceAccount, &t.Verified, &bound); err != nil {
			return a, err
		}
		if !i.AllowsAppID(t.AppID) {
			continue
		}
		if bound != nil {
			t.Binding = strconv.FormatInt(bound.UnixMicro(), 10)
		}
		if len(funcs) > 0 {
			if err = json.Unmarshal(funcs, &t.Funcs); err != nil {
				return a, err
			}
		}
		a.accounts = append(a.accounts, t)
	}
	return a, rows.Err()
}

func Actions() map[string][]string {
	result := make(map[string][]string, len(actions))
	for grant, names := range actions {
		result[grant] = slices.Clone(names)
		if slices.Contains(domains, grant) {
			result[grant] = append(result[grant], syncStatus)
		}
		for _, name := range names {
			if slices.Contains(approvalTools, name) {
				result[grant] = append(result[grant], "get_mcp_operation_result")
				break
			}
		}
	}
	return result
}

// Grants are explicit. Adding a new action never extends an old token.
var prerequisites = map[string][]string{
	"mp.draft": {"mp.commit"},
	"key.bind": {"key.read"}, "key.policy": {"key.read"},
	"project.edit": {"project.read"}, "project.delete": {"project.read"}, "project.detail": {"project.read"},
	"project.manage": {"project.read"}, "project.link": {"project.read"}, "project.assign": {"project.read"},
	"oa.add": {"oa.read"}, "oa.edit": {"oa.read"}, "oa.push": {"oa.read"}, "oa.create": {"oa.read"},
	"oa.cover": {"oa.read", "oa.edit"}, "oa.insert": {"oa.read", "oa.edit"}, "oa.image": {"oa.read"}, "oa.writing": {"oa.read"},
	"oa.menu_edit": {"oa.menu"}, "oa.menu_publish": {"oa.menu"}, "oa.reply_edit": {"oa.reply"},
	"oa.publish": {"oa.wechat"}, "oa.mass": {"oa.wechat"}, "oa.jobs": {"oa.records", "oa.publish", "oa.wechat"}, "oa.mass_jobs": {"oa.records", "oa.mass", "oa.wechat"},
}

var approvalTools = []string{
	"patch_key_bindings", "update_key_policy",
	"set_project_authorizers", "assign_project_members", "refresh_authorizer_profile", "update_dispatch_config", "invite_member",
	"commit_mp_code", "import_and_commit_mp_code", "submit_mp_audit", "set_mp_auto_release", "release_mp_version", "revert_mp_version",
	"create_image_job", "run_writing_assistant", "update_auto_reply", "publish_menu", "publish_article", "mass_send", "manage_publish_job", "manage_mass_job",
}

func (a access) authorizeArgs(name string, t target, raw json.RawMessage) error {
	if name == "list_templates" || name == "list_authorizers" {
		if a.visible(name) {
			return nil
		}
		return tenant.ErrForbidden
	}
	if !a.allowed(name, t) {
		return tenant.ErrForbidden
	}
	var p struct {
		Auto     bool   `json:"auto_release"`
		Role     string `json:"role"`
		Audience struct {
			Kind string `json:"kind"`
		} `json:"audience"`
		AppIDs []string `json:"appids"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return project.ErrInput
	}
	switch name {
	case "submit_mp_audit":
		if p.Auto && !a.allowed("set_mp_auto_release", t) {
			return tenant.ErrForbidden
		}
	case "invite_member":
		if p.Role == "admin" && a.role != tenantperm.RoleOwner {
			return tenant.ErrForbidden
		}
	case "mass_send", "estimate_mass_audience":
		if (p.Audience.Kind == "openids" || p.Audience.Kind == "filter") && (!t.ServiceAccount || !a.allowed("get_fan_summary", t)) {
			return tenant.ErrForbidden
		}
	case "set_project_authorizers":
		for _, id := range p.AppIDs {
			acct, ok := a.account(id)
			if !ok || acct.Status != 1 {
				return tenant.ErrForbidden
			}
		}
	}
	return nil
}
