package mcp

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/reconcile"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/sms"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type SMSProviderLister interface {
	List(context.Context) ([]sms.ProviderView, error)
}

type diagnostics struct {
	db  *sql.DB
	wx  reconcile.Lister
	sms SMSProviderLister
}

func platformTools(agents AgentConfigs, models ModelCatalog, db *sql.DB, services *PlatformServices) []toolDefinition {
	if services == nil {
		services = &PlatformServices{}
	}
	d := diagnostics{db: db, wx: wxopen.NewClient(), sms: services.SMS}
	defs := aiConfigTools(agents, models)
	defs = append(defs, d.platform()...)
	defs = append(defs, d.costs(models)...)
	defs = append(defs, d.prompts()...)
	return append(defs, approvalTools(services.Cache)...)
}

type filters struct {
	id, tenantID, tokenID int64
	appid, runKey         string
	version, otherVersion int
	limit, offset         int
	from, until           time.Time
}

var appPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

func diagnostic(name string, permission string, required, optional string, run func(context.Context, filters) (any, error)) toolDefinition {
	props := map[string]any{}
	for _, key := range strings.Fields(required + " " + optional) {
		switch key {
		case "version", "other_version", "limit", "offset":
			props[key] = argType("integer")
		default:
			props[key] = argType("string")
		}
	}
	return defineTool(name, "mcp_"+name, permission, props, strings.Fields(required), func(ctx context.Context, in arguments, _ writeAudit) (any, error) {
		for key := range in {
			if props[key] == nil {
				return nil, errInvalidArguments
			}
		}
		for _, key := range strings.Fields(required) {
			if in[key] == nil {
				return nil, errInvalidArguments
			}
		}
		q, err := parseFilters(in)
		if err != nil {
			return nil, err
		}
		return run(ctx, q)
	})
}

func parseFilters(in arguments) (filters, error) {
	q := filters{limit: 30}
	for key, dst := range map[string]*int64{"id": &q.id, "tenant_id": &q.tenantID, "token_id": &q.tokenID} {
		if _, ok := in[key]; !ok {
			continue
		}
		s, err := requiredName(in, key)
		if err != nil {
			return q, err
		}
		*dst, err = strconv.ParseInt(s, 10, 64)
		if err != nil || *dst == 0 || (*dst < 0 && key != "id") {
			return q, errInvalidArguments
		}
	}
	for key, dst := range map[string]*int{"version": &q.version, "other_version": &q.otherVersion, "limit": &q.limit, "offset": &q.offset} {
		v, ok, err := field[int](in, key)
		if err != nil || ok && (v < 0 || key != "offset" && v == 0) {
			return q, errInvalidArguments
		}
		if ok {
			*dst = v
		}
	}
	if q.limit > 100 {
		return q, errInvalidArguments
	}
	var err error
	if in["appid"] != nil {
		q.appid, err = requiredName(in, "appid")
		if err != nil || !appPattern.MatchString(q.appid) {
			return q, errInvalidArguments
		}
	}
	if in["run_key"] != nil {
		q.runKey, err = requiredName(in, "run_key")
		if err != nil || len(q.runKey) > 64 {
			return q, errInvalidArguments
		}
	}
	q.until = time.Now().UTC()
	for _, key := range []string{"until", "from"} {
		if key == "from" {
			q.from = q.until.Add(-24 * time.Hour)
		}
		if in[key] == nil {
			continue
		}
		s, err := requiredName(in, key)
		if err != nil {
			return q, err
		}
		v, err := time.Parse(time.RFC3339, s)
		if err != nil || v.Year() < 1970 {
			return q, errInvalidArguments
		}
		if key == "from" {
			q.from = v
		} else {
			q.until = v
		}
	}
	if !q.from.Before(q.until) || q.until.Sub(q.from) > 31*24*time.Hour {
		return q, errInvalidArguments
	}
	return q, nil
}

// Queries below project a fixed set of safe columns. Do not select whole domain
// records, credential fields, free-form errors or request/response bodies.
func (d diagnostics) rows(ctx context.Context, query string, args ...any) ([]map[string]any, error) {
	rows, err := d.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // Read-only cursor.
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	items := []map[string]any{}
	values := make([]any, len(cols))
	dest := make([]any, len(cols))
	for i := range dest {
		dest[i] = &values[i]
	}
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		row := make(map[string]any, len(cols))
		for i, key := range cols {
			v := values[i]
			if raw, ok := v.([]byte); ok {
				v = string(raw)
			}
			row[key] = v
		}
		items = append(items, row)
	}
	return items, rows.Err()
}

func (d diagnostics) one(ctx context.Context, query string, args ...any) (any, error) {
	rows, err := d.rows(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, sql.ErrNoRows
	}
	return rows[0], nil
}

func (d diagnostics) page(ctx context.Context, q filters, window bool, query string, args ...any) (any, error) {
	rows, err := d.rows(ctx, query+" LIMIT ? OFFSET ?", append(args, q.limit+1, q.offset)...)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"items": rows}
	if len(rows) > q.limit {
		out["items"] = rows[:q.limit]
		out["next_offset"] = q.offset + q.limit
	}
	if window {
		out["from"] = q.from
		out["until"] = q.until
	}
	return out, nil
}

const (
	paging           = "limit offset"
	history          = "from until limit offset"
	callbackColumns  = "SELECT CAST(id AS CHAR) AS id,source,authorizer_appid,info_type,msg_type,process_status,received_at"
	callbackSelect   = callbackColumns + " FROM callback_event"
	customerSelect   = `SELECT CAST(id AS CHAR) AS id,CASE WHEN CHAR_LENGTH(phone)=11 THEN CONCAT(LEFT(phone,3),'****',RIGHT(phone,4)) END AS masked_phone,status,tenant_quota,created_at,last_login_at FROM account`
	tenantSelect     = `SELECT CAST(id AS CHAR) AS id,name,CAST(owner_account_id AS CHAR) AS owner_account_id,status,created_at FROM tenant`
	authorizerSelect = `SELECT appid,account_type,nick_name,CAST(tenant_id AS CHAR) AS tenant_id,tenant_bound_at,auth_status,authorized_at,unauthorized_at,updated_at FROM authorizer`
)

// The same exact keys gate reads, approval requests and the confirmation snapshot.
var systemSettingKeys = []string{"platform_name", "platform_base_url", "wechat_callback_origin", "user_auth_public_origins", "console_origin", "oa_console_origin", "oa_auth_origin", "user_auth_redirect_hosts", "project_mcp_origin", "tenant_quota_default", "sms_daily_limit"}
var systemKeys = "('" + strings.Join(systemSettingKeys, "','") + "')"

func (d diagnostics) platform() []toolDefinition {
	return []toolDefinition{
		diagnostic("get_platform_dashboard", readStatus, "", "", func(ctx context.Context, _ filters) (any, error) {
			return d.one(ctx, `SELECT NOW(6) AS checked_at,(SELECT COUNT(*) FROM account WHERE status=1) AS customers,
   (SELECT COUNT(*) FROM tenant WHERE status=1) AS tenants,(SELECT COUNT(*) FROM authorizer WHERE auth_status=1) AS authorized,
   (SELECT COUNT(*) FROM authorizer WHERE tenant_id IS NULL) AS unassigned`)
		}),
		diagnostic("get_platform_status", readStatus, "", "", func(ctx context.Context, _ filters) (any, error) {
			return d.one(ctx, `SELECT NOW(6) AS checked_at,s.component_appid,s.initialized_at,
   t.updated_at AS ticket_received_at,t.expires_at AS ticket_expires_at,
   a.updated_at AS token_updated_at,a.expires_at AS token_expires_at FROM system_config s
   LEFT JOIN component_secret t ON t.component_appid=s.component_appid AND t.kind='verify_ticket'
   LEFT JOIN component_secret a ON a.component_appid=s.component_appid AND a.kind='access_token' WHERE s.singleton='X'`)
		}),
		diagnostic("diagnose_platform", readStatus, "", "", func(ctx context.Context, _ filters) (any, error) {
			return d.rows(ctx, `SELECT NOW(6) AS checked_at,k.kind,c.updated_at,c.expires_at,
   CASE WHEN c.id IS NULL OR c.value='' THEN 'missing' WHEN c.expires_at IS NULL THEN 'unknown'
   WHEN c.expires_at<=NOW(6) THEN 'expired' ELSE 'within_lifetime' END AS local_state
   FROM (SELECT 'verify_ticket' AS kind UNION ALL SELECT 'access_token') k
   JOIN system_config s ON s.singleton='X' LEFT JOIN component_secret c ON c.component_appid=s.component_appid AND c.kind=k.kind`)
		}),
		diagnostic("get_authorizer_health", readAuthorizers, "appid", "", func(ctx context.Context, q filters) (any, error) {
			health, err := d.one(ctx, `SELECT NOW(6) AS checked_at,x.appid,a.id IS NOT NULL AS profile_present,a.auth_status,a.tenant_id IS NOT NULL AND a.tenant_bound_at IS NOT NULL AND (a.unauthorized_at IS NULL OR a.tenant_bound_at>=a.unauthorized_at) AS current_binding,
   COALESCE(t.refresh_token<>'',0) AS has_refresh_credential,t.expires_at,
   COALESCE(t.access_token<>'' AND t.expires_at>NOW(6),0) AS within_lifetime
   FROM (SELECT ? AS appid) x LEFT JOIN authorizer a ON a.appid=x.appid LEFT JOIN authorizer_token t ON t.authorizer_appid=x.appid WHERE a.id IS NOT NULL OR t.id IS NOT NULL`, q.appid)
			if err != nil {
				return nil, err
			}
			// Only operational categories and sanitized error identifiers. Never return
			// statistics, billing data, raw response text or inactive ownership records.
			states, err := d.rows(ctx, `SELECT s.kind,s.state,MAX(s.updated_at) AS checked_at,MAX(s.stat_date) AS last_date,
 CASE
 WHEN s.message='小程序尚未完成流量主签约' THEN '微信 1735'
 WHEN s.message='微信统计返回字段类型不匹配' THEN 'field_type'
 WHEN s.message='微信统计请求超时' OR s.message='公众号统计请求超时' THEN 'timeout'
 WHEN s.message='微信统计请求或响应异常' THEN 'wechat_transport'
 WHEN s.message='公众号统计连接或响应异常' THEN 'oa_transport'
 WHEN s.message LIKE '公众号账号复核异常%' THEN CONCAT('oa_account ',REGEXP_SUBSTR(s.message,'HTTP [0-9]{3}'))
 WHEN s.message LIKE '公众号统计导出异常%' THEN CONCAT('oa_export ',REGEXP_SUBSTR(s.message,'HTTP [0-9]{3}'))
 ELSE REGEXP_SUBSTR(s.message,'(微信 |HTTP )-?[0-9]{1,8}') END AS diagnostic
 FROM workspace_analytics_day s JOIN authorizer a ON BINARY a.appid=s.appid AND a.tenant_id=s.tenant_id
 AND s.ownership=CAST(UNIX_TIMESTAMP(a.tenant_bound_at)*1000000 AS SIGNED)
 WHERE a.appid=? AND a.auth_status=1 AND (a.unauthorized_at IS NULL OR a.tenant_bound_at>=a.unauthorized_at)
 AND s.stat_date>=CURRENT_DATE - INTERVAL 60 DAY
 GROUP BY s.kind,s.state,diagnostic ORDER BY checked_at DESC LIMIT 48`, q.appid)
			if err != nil {
				return nil, err
			}
			health.(map[string]any)["analytics_sync"] = states
			return health, nil
		}),
		diagnostic("list_callback_events", readCallbacks, "", "appid "+history, func(ctx context.Context, q filters) (any, error) {
			return d.page(ctx, q, true, callbackSelect+` WHERE received_at>=? AND received_at<? AND (?='' OR authorizer_appid=?) ORDER BY received_at DESC,id DESC`, q.from, q.until, q.appid, q.appid)
		}),
		diagnostic("get_callback_event_summary", readCallbacks, "id", "", func(ctx context.Context, q filters) (any, error) {
			return d.one(ctx, callbackSelect+" WHERE id=?", q.id)
		}),
		diagnostic("decrypt_callback_event", decryptCallbacks, "id", "", d.decryptCallbackEvent),
		diagnostic("list_token_audits", readTokens, "", "appid "+history, func(ctx context.Context, q filters) (any, error) {
			return d.page(ctx, q, true, `SELECT CAST(id AS CHAR) AS id,caller_kind,token_kind,target_appid,action,result_code,request_id,created_at FROM token_audit
   WHERE created_at>=? AND created_at<? AND (?='' OR target_appid=?) ORDER BY created_at DESC,id DESC`, q.from, q.until, q.appid, q.appid)
		}),
		diagnostic("preview_authorizer_reconcile", readAuthorizers, "", "", d.previewReconcile),
		diagnostic("list_customers", readCustomers, "", paging, func(ctx context.Context, q filters) (any, error) {
			return d.page(ctx, q, false, customerSelect+" ORDER BY created_at DESC,id DESC")
		}),
		diagnostic("get_customer", readCustomers, "id", "", func(ctx context.Context, q filters) (any, error) {
			return d.one(ctx, customerSelect+" WHERE id=?", q.id)
		}),
		diagnostic("list_tenants", readCustomers, "", paging, func(ctx context.Context, q filters) (any, error) {
			return d.page(ctx, q, false, tenantSelect+" ORDER BY created_at DESC,id DESC")
		}),
		diagnostic("get_tenant", readCustomers, "tenant_id", "", func(ctx context.Context, q filters) (any, error) {
			return d.one(ctx, tenantSelect+" WHERE id=?", q.tenantID)
		}),
		diagnostic("list_tenant_authorizers", readAuthorizers, "tenant_id", paging, func(ctx context.Context, q filters) (any, error) {
			return d.page(ctx, q, false, authorizerSelect+" WHERE tenant_id=? ORDER BY created_at DESC,appid", q.tenantID)
		}),
		diagnostic("list_unassigned_authorizers", readAuthorizers, "", paging, func(ctx context.Context, q filters) (any, error) {
			return d.page(ctx, q, false, authorizerSelect+" WHERE tenant_id IS NULL ORDER BY created_at DESC,appid")
		}),
		diagnostic("get_authorizer", readAuthorizers, "appid", "", func(ctx context.Context, q filters) (any, error) {
			return d.one(ctx, authorizerSelect+" WHERE appid=?", q.appid)
		}),
		diagnostic("get_system_settings", readSystem, "", "", func(ctx context.Context, _ filters) (any, error) {
			return d.rows(ctx, `SELECT config_key,config_value FROM system_config WHERE singleton IS NULL AND config_key IN `+systemKeys+" ORDER BY config_key")
		}),
		diagnostic("check_platform_configuration", readSystem, "", "", func(ctx context.Context, _ filters) (any, error) {
			return d.rows(ctx, `SELECT config_key,COALESCE(TRIM(config_value)<>'',0) AS configured,updated_at FROM system_config WHERE singleton IS NULL AND config_key IN `+systemKeys+" ORDER BY config_key")
		}),
		diagnostic("get_public_site", readSystem, "", "", func(ctx context.Context, _ filters) (any, error) {
			return d.one(ctx, `SELECT (SELECT config_value FROM system_config WHERE config_key='platform_name') AS platform_name,
   wechat_name,icp_number,police_number,public_site_icon_storage_id<>0 AS has_icon,wechat_qrcode_storage_id<>0 AS has_qrcode FROM platform_setting WHERE id=-1`)
		}),
		diagnostic("get_storage_status", readSystem, "", "", func(ctx context.Context, _ filters) (any, error) {
			return d.one(ctx, `SELECT provider,config_json IS NOT NULL AS has_config,secret_ciphertext<>'' AS has_secret,updated_at FROM storage_config WHERE id=-1`)
		}),
		diagnostic("list_sms_providers", readSystem, "", "", d.smsStatus),
		diagnostic("list_mcp_tokens", readMCPAudit, "", paging, func(ctx context.Context, q filters) (any, error) {
			tokens, err := NewTokenRepository(d.db, nil).listPage(ctx, time.Now().UTC(), q.limit+1, q.offset)
			if err != nil {
				return nil, err
			}
			out := map[string]any{}
			if len(tokens) > q.limit {
				tokens = tokens[:q.limit]
				out["next_offset"] = q.offset + q.limit
			}
			items := make([]map[string]any, 0, len(tokens))
			for _, t := range tokens {
				items = append(items, map[string]any{"id": strconv.FormatInt(t.ID, 10), "fingerprint": t.Fingerprint, "permissions": t.Permissions,
					"created_by": strconv.FormatInt(t.CreatedBy, 10), "created_at": t.CreatedAt, "expires_at": t.ExpiresAt, "last_used_at": t.LastUsedAt, "revoked_at": t.RevokedAt})
			}
			out["items"] = items
			return out, nil
		}),
		diagnostic("list_mcp_call_logs", readMCPAudit, "", "token_id "+history, func(ctx context.Context, q filters) (any, error) {
			return d.page(ctx, q, true, `SELECT CAST(id AS CHAR) AS id,CAST(token_id AS CHAR) AS token_id,CAST(actor_id AS CHAR) AS actor_id,
   tool_name,result_code,CAST(object_id AS CHAR) AS object_id,target_ref,request_id,duration_ms,created_at FROM mcp_call_logs
   WHERE created_at>=? AND created_at<? AND (?=0 OR token_id=?) ORDER BY created_at DESC,id DESC`, q.from, q.until, q.tokenID, q.tokenID)
		}),
	}
}

var errNoLiveToken = errors.New("没有可用的服务商令牌，尚未向微信核实")
var errWechatUnavailable = errors.New("微信授权方列表读取失败，未生成对账结果")

func (d diagnostics) previewReconcile(ctx context.Context, _ filters) (any, error) {
	var appid, token string
	err := d.db.QueryRowContext(ctx, `SELECT c.component_appid,c.value FROM component_secret c JOIN system_config s ON s.singleton='X' AND s.component_appid=c.component_appid
 WHERE c.kind='access_token' AND c.value<>'' AND c.expires_at>NOW(6)`).Scan(&appid, &token)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNoLiveToken
	}
	if err != nil {
		return nil, err
	}
	ids, err := reconcile.FetchAllAppIDs(ctx, d.wx, token, appid, reconcile.DefaultPageSize, reconcile.DefaultMaxPages)
	if err != nil {
		return nil, errWechatUnavailable
	}
	diff, state, err := reconcile.Compare(ctx, ids, authorizer.NewRepository(d.db, nil))
	if err != nil {
		return nil, err
	}
	return map[string]any{"checked_at": time.Now().UTC(), "wechat_total": len(ids), "credential_total": len(state.CredentialAppIDs), "profile_total": len(state.ProfileAppIDs), "wechat_only": diff.WxOnly, "local_only": diff.LocalOnly, "missing_profile": diff.MissingProfile, "both": diff.Both}, nil
}

func (d diagnostics) smsStatus(ctx context.Context, _ filters) (any, error) {
	if d.sms == nil {
		return nil, errors.New("SMS providers unavailable")
	}
	items, err := d.sms.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(items))
	for _, p := range items {
		out = append(out, map[string]any{"provider": p.Provider, "enabled": p.Enabled, "credentials_configured": p.AccessKeyIDConfigured && p.AccessKeySecretConfigured, "template_configured": p.TemplateCode != "" && p.SignName != ""})
	}
	return out, nil
}
