package projectmcp

import (
	"encoding/json"
	"slices"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

type contract struct{ required, optional []string }

func statsContract(required, optional []string) contract {
	return contract{required, append(optional, "project_id", "appid", "end", "days", "page", "limit")}
}

var extra = map[string]contract{
	"list_key_policies":          {},
	"list_access_keys":           {},
	"get_key_permissions":        {[]string{"key_id"}, nil},
	"preview_key_change":         {[]string{"version"}, []string{"key_id", "add", "remove", "code", "name", "document", "remark"}},
	"patch_key_bindings":         {[]string{"key_id", "version", "add", "remove"}, nil},
	"create_key_policy":          {[]string{"code", "name", "document"}, []string{"remark"}},
	"update_key_policy":          {[]string{"code", "version", "name", "document"}, []string{"remark"}},
	"get_mp_analytics":           statsContract([]string{"view"}, []string{"metric"}),
	"get_mp_traffic_sources":     statsContract([]string{"view"}, []string{"source"}),
	"get_mp_retention":           statsContract(nil, nil),
	"get_mp_pages":               statsContract(nil, nil),
	"get_mp_portrait":            {nil, []string{"project_id", "appid", "end", "page", "limit"}},
	"get_oa_analytics":           statsContract([]string{"view"}, []string{"metric"}),
	"get_oa_read_sources":        statsContract([]string{"view"}, []string{"source"}),
	"get_ad_revenue":             statsContract([]string{"view", "scope"}, []string{"metric", "group", "slot"}),
	"get_ad_units":               statsContract([]string{"view", "scope"}, []string{"slot"}),
	"get_ad_settlements":         statsContract([]string{"view", "scope"}, []string{"id"}),
	syncStatus:                   statsContract([]string{"view", "scope"}, nil),
	"create_project":             {[]string{"name"}, []string{"description"}},
	"update_project":             {[]string{"project_id", "version"}, []string{"name", "description"}},
	"set_project_authorizers":    {[]string{"project_id", "version", "appids"}, nil},
	"assign_project_members":     {[]string{"project_id", "version", "member_ids"}, nil},
	"invite_member":              {[]string{"phone", "role"}, nil},
	"refresh_authorizer_profile": {[]string{"appid"}, nil},
	"update_dispatch_config":     {[]string{"appid", "url", "enabled"}, nil},
	"get_mp_trial_qrcode":        {[]string{"appid"}, []string{"path"}},
	"list_mp_drafts":             {[]string{"appid"}, nil},
	"import_and_commit_mp_code":  {[]string{"appid", "draft_id", "draft_created_at", "project_id", "user_version"}, []string{"user_desc", "ext_json"}},
	"commit_mp_code":             {[]string{"appid", "template_id", "user_version"}, []string{"user_desc", "ext_json"}},
	"submit_mp_audit":            {[]string{"appid", "version_id"}, []string{"auto_release", "version_desc", "feedback_info", "item_list"}},
	"set_mp_auto_release":        {[]string{"appid", "version_id", "audit_id", "auto_release"}, nil},
	"release_mp_version":         {[]string{"appid", "version_id", "audit_id"}, nil},
	"revert_mp_version":          {[]string{"appid", "app_version"}, nil},
	"prepare_draft_asset":        {[]string{"appid", "name", "content_type", "size"}, nil},
	"confirm_draft_asset":        {[]string{"appid", "ticket", "key"}, nil},
	"set_draft_cover":            {[]string{"appid", "draft_id", "article_id", "article_revision", "asset_id"}, nil},
	"insert_article_image":       {[]string{"appid", "draft_id", "article_id", "article_revision", "asset_id"}, []string{"after_quote"}},
	"quote_image_generation":     {[]string{"appid", "draft_id", "article_id", "purpose", "prompt"}, nil},
	"create_image_job":           {[]string{"appid", "draft_id", "article_id", "purpose", "prompt", "quote_id", "request_id", "points"}, nil},
	"get_image_job":              {[]string{"appid", "job_id"}, nil},
	"run_writing_assistant":      {[]string{"appid", "operation", "request_id"}, []string{"instruction", "title", "blocks", "selection", "direction"}},
	"get_fan_summary":            {[]string{"appid"}, nil},
	"list_fan_tags":              {[]string{"appid"}, nil},
	"get_fan_sync_status":        {[]string{"appid"}, nil},
	"save_menu_draft":            {[]string{"appid", "draft"}, nil},
	"update_auto_reply":          {[]string{"appid", "config"}, nil},
	"publish_menu":               {[]string{"appid", "draft_id", "version", "revision"}, []string{"action"}},
	"publish_article":            {[]string{"appid", "media_id", "revision"}, []string{"confirmed_revision", "scheduled_at"}},
	"estimate_mass_audience":     {[]string{"appid", "audience"}, nil},
	"mass_send":                  {[]string{"appid", "media_id", "revision", "audience"}, []string{"confirmed_revision", "scheduled_at", "allow_reprint"}},
	"manage_publish_job":         {[]string{"appid", "job_id", "version", "action"}, []string{"scheduled_at"}},
	"manage_mass_job":            {[]string{"appid", "job_id", "version", "action"}, []string{"scheduled_at"}},
	"get_mcp_operation_result":   {[]string{"request_id"}, nil},
	"get_project":                {[]string{"project_id"}, nil},
	"get_workspace":              {nil, nil},
	"get_my_permissions":         {nil, nil},
	"list_members":               {nil, nil},
	"list_roles":                 {nil, nil},
	"get_member_permissions":     {[]string{"account_id"}, nil},
	"list_authorizers":           {nil, nil},
	"get_authorizer":             {[]string{"appid"}, nil},
	"get_authorizer_permissions": {[]string{"appid"}, nil},
	"diagnose_authorizer":        {[]string{"appid"}, nil},
	"get_dispatch_config":        {[]string{"appid"}, nil},
	"get_mp_version_status":      {[]string{"appid"}, nil},
	"list_mp_versions":           {[]string{"appid"}, []string{"limit", "offset"}},
	"list_mp_audits":             {[]string{"appid"}, []string{"limit", "offset"}},
	"get_mp_categories":          {[]string{"appid"}, nil},
	"get_mp_privacy":             {[]string{"appid"}, []string{"privacy_ver"}},
	"list_templates":             {nil, nil},
	"get_credit_balance":         {nil, nil},
	"list_credit_ledger":         {nil, []string{"filter", "before_id", "before_at", "limit"}},
	"list_operation_logs":        {nil, []string{"limit", "offset"}},
	"get_oa_capabilities":        {[]string{"appid"}, nil},
	"list_platform_drafts":       {[]string{"appid"}, []string{"limit", "offset", "query"}},
	"get_platform_draft":         {[]string{"appid", "draft_id"}, []string{"article_id"}},
	"get_draft_push_status":      {[]string{"appid", "draft_id"}, nil},
	"check_platform_draft":       {[]string{"appid", "draft_id"}, nil},
	"create_platform_draft":      {[]string{"appid", "article"}, nil},
	"copy_platform_draft":        {[]string{"appid", "draft_id", "article_ids"}, nil},
	"import_wechat_draft":        {[]string{"appid", "media_id", "revision", "indices"}, nil},
	"add_platform_article":       {[]string{"appid", "draft_id", "revision", "article"}, []string{"before_id"}},
	"update_platform_article":    {[]string{"appid", "draft_id", "article_id", "article_revision", "article"}, nil},
	"list_wechat_drafts":         {[]string{"appid"}, []string{"limit", "offset"}},
	"get_wechat_draft":           {[]string{"appid", "media_id"}, nil},
	"push_platform_draft":        {[]string{"appid", "draft_id", "revision"}, nil},
	"list_materials":             {[]string{"appid", "kind"}, []string{"limit", "offset"}},
	"get_material":               {[]string{"appid", "media_id"}, nil},
	"list_publish_jobs":          {[]string{"appid"}, []string{"limit", "offset"}},
	"get_publish_job":            {[]string{"appid", "job_id"}, nil},
	"list_published_articles":    {[]string{"appid"}, []string{"limit", "offset"}},
	"get_published_article":      {[]string{"appid", "article_id"}, nil},
	"get_analytics_report":       {[]string{"appid"}, nil},
	"get_article_analytics":      {[]string{"appid", "msgid"}, nil},
	"get_mass_analytics":         {[]string{"appid"}, nil},
	"get_live_menu":              {[]string{"appid"}, nil},
	"get_menu_drafts":            {[]string{"appid"}, nil},
	"compare_menu":               {[]string{"appid"}, nil},
	"get_auto_reply":             {[]string{"appid"}, nil},
	"test_auto_reply":            {[]string{"appid", "kind", "value"}, nil},
}

func (c contract) schema(name string, a access) map[string]any {
	props := map[string]any{}
	for _, k := range slices.Concat(c.required, c.optional) {
		f := map[string]any{"type": "string", "minLength": 1}
		switch k {
		case "appid":
			ids := []string{}
			for _, acct := range a.accounts {
				if a.allowed(name, acct) {
					ids = append(ids, acct.AppID)
				}
			}
			f["enum"] = ids
		case "appids", "member_ids":
			items := map[string]any{"type": "string", "minLength": 1}
			if k == "appids" {
				ids := []string{}
				for _, acct := range a.accounts {
					if acct.Status == 1 {
						ids = append(ids, acct.AppID)
					}
				}
				items["enum"] = ids
			}
			f = map[string]any{"type": "array", "items": items, "uniqueItems": true}
		case "version", "size":
			f = map[string]any{"type": "integer", "minimum": 1}
			if k == "version" && (name == "manage_mass_job" || name == "manage_publish_job") {
				f["minimum"] = 0
			}
		case "enabled", "allow_reprint", "auto_release":
			f = map[string]any{"type": "boolean"}
			if k == "auto_release" && name == "submit_mp_audit" && (!a.has(tenantperm.MPRelease) || !slices.Contains(a.token.Grants, "mp.auto_release")) {
				f["enum"] = []bool{false}
			}
		case "item_list", "blocks":
			f = map[string]any{"type": "array", "items": map[string]string{"type": "object"}}
		case "draft", "audience", "config":
			f = map[string]any{"type": "object"}
		case "role":
			f["enum"] = []string{"user"}
			if a.role == tenantperm.RoleOwner {
				f["enum"] = []string{"user", "admin"}
			}
		case "operation":
			f["enum"] = []string{"write", "continue", "compose", "format", "review"}
		case "purpose":
			f["enum"] = []string{"body", "cover"}
		case "add", "remove":
			ids := []string{}
			for _, acct := range a.accounts {
				if a.token.AllowsAppID(acct.AppID) {
					ids = append(ids, acct.AppID)
				}
			}
			f = map[string]any{"type": "array", "items": map[string]any{
				"type": "object", "additionalProperties": false, "required": []string{"policy_code", "appids"},
				"properties": map[string]any{
					"policy_code": map[string]any{"type": "string", "minLength": 1},
					"appids":      map[string]any{"type": "array", "minItems": 1, "uniqueItems": true, "items": map[string]any{"type": "string", "enum": ids}},
				},
			}}
		case "document":
			f = map[string]any{"type": "object"}
		case "description", "remark":
			delete(f, "minLength")
		case "days":
			f = map[string]any{"type": "integer", "enum": []int{7, 14, 30}}
		case "page":
			f = map[string]any{"type": "integer", "minimum": 1, "maximum": 1000000}
		case "group":
			f["enum"] = []string{"account", "slot"}
		case "limit":
			f = map[string]any{"type": "integer", "minimum": 1, "maximum": 50}
		case "offset", "before_at", "draft_created_at":
			f = map[string]any{"type": "integer", "minimum": 0}
		case "privacy_ver":
			f = map[string]any{"type": "integer", "enum": []int{1, 2}}
		case "indices":
			f = map[string]any{"type": "array", "items": map[string]string{"type": "integer"}, "minItems": 1, "maxItems": 8}
		case "article_ids":
			f = map[string]any{"type": "array", "items": map[string]string{"type": "string"}, "minItems": 1, "maxItems": 8}
		case "article":
			fields := map[string]any{}
			for _, key := range []string{"title", "author", "content", "digest", "content_source_url", "cover_asset_id", "thumb_media_id", "markdown", "quote", "replacement"} {
				fields[key] = map[string]string{"type": "string"}
			}
			if name != "update_platform_article" {
				delete(fields, "quote")
				delete(fields, "replacement")
			}
			for _, key := range []string{"need_open_comment", "only_fans_can_comment"} {
				fields[key] = map[string]any{"type": "integer", "enum": []int{0, 1}}
			}
			f = map[string]any{"type": "object", "properties": fields, "additionalProperties": false, "minProperties": 1}
		}
		props[k] = f
	}
	if tool, ok := statTools[name]; ok {
		tool.schema(a, name, props)
	}
	return map[string]any{"type": "object", "properties": props, "required": append([]string{}, c.required...), "additionalProperties": false}
}

func parseExtra(name string, raw []byte) (map[string]json.RawMessage, error) {
	c, ok := extra[name]
	if !ok {
		return nil, project.ErrInput
	}
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, project.ErrInput
	}
	for _, key := range c.required {
		if fields[key] == nil {
			return nil, project.ErrInput
		}
	}
	for k, v := range fields {
		if string(v) == "null" || (!slices.Contains(c.required, k) && !slices.Contains(c.optional, k)) {
			return nil, project.ErrInput
		}
	}
	return fields, nil
}
