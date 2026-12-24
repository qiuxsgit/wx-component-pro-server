package mcp

import (
	"context"
	"database/sql"
	"encoding/json"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

// Snapshot is shown only to the authenticated signer and read again on POST.
// It includes revision fields and human-readable target details, never credentials.
func (p Approval) Snapshot(ctx context.Context, db *sql.DB, agents *oaedit.AgentRepository) (any, *oaedit.AgentProbe, error) {
	var in struct {
		AppID    string `json:"appid"`
		ID       int64  `json:"id,string"`
		TenantID *int64 `json:"tenant_id,string"`
		OwnerID  int64  `json:"owner_account_id,string"`
		Version  int    `json:"version"`
		Expected int    `json:"expected_version"`
		Key      string `json:"key"`
	}
	if err := json.Unmarshal(p.Params, &in); err != nil {
		return nil, nil, ErrTokenInput
	}
	d := diagnostics{db: db}
	var view any
	var err error
	switch p.Tool {
	case "refresh_component_token":
		view, err = d.one(ctx, `SELECT s.component_appid,c.updated_at FROM system_config s LEFT JOIN component_secret c ON s.component_appid=c.component_appid AND c.kind='access_token' WHERE s.singleton='X'`)
	case "refresh_authorizer_token":
		view, err = d.one(ctx, `SELECT a.appid,a.nick_name,a.tenant_bound_at,a.updated_at,t.updated_at AS token_updated_at FROM authorizer a JOIN authorizer_token t ON t.authorizer_appid=a.appid WHERE a.appid=? AND a.auth_status=1 AND t.refresh_token<>''`, in.AppID)
	case "create_tenant":
		view, err = d.one(ctx, `SELECT CAST(id AS CHAR) AS owner_account_id,CONCAT(LEFT(phone,3),'****',RIGHT(phone,4)) AS masked_phone,updated_at FROM account WHERE id=? AND status=1`, in.OwnerID)
	case "update_tenant", "set_tenant_status":
		view, err = d.one(ctx, `SELECT name,status,updated_at FROM tenant WHERE id=? AND status<>2`, in.TenantID)
	case "test_file_storage":
		view, err = d.one(ctx, `SELECT provider,updated_at FROM storage_config WHERE id=-1 AND provider<>''`)
	case "update_public_site":
		view, err = d.one(ctx, `SELECT s.config_value AS platform_name,s.updated_at AS brand_updated_at,p.wechat_name,p.wechat_guide,p.icp_number,p.icp_url,p.police_number,p.police_url,p.updated_at FROM platform_setting p LEFT JOIN system_config s ON s.config_key='platform_name' WHERE p.id=-1`)
	case "restore_ai_prompt_version":
		view, err = d.one(ctx, `SELECT p.kind,p.name,p.content AS current_content,v.content AS requested_content FROM oa_prompt p JOIN oa_prompt_version v ON v.prompt_id=p.id
   WHERE p.id=? AND p.content IS NOT NULL AND v.version=? AND (SELECT MAX(h.version) FROM oa_prompt_version h WHERE h.prompt_id=p.id)=?`, in.ID, in.Version, in.Expected)
	case "test_ai_agent":
		probe, err := agents.PrepareProbe(ctx, in.ID)
		if err != nil {
			return nil, nil, err
		}
		return map[string]any{"agent": probe.Agent, "version": probe.Version, "provider": probe.Provider, "model": probe.Model,
			"reference_price_per_million_cny": probe.Rate, "max_output_tokens": 256}, &probe, nil
	case "replay_callback_event":
		view, err = d.one(ctx, `SELECT e.source,e.authorizer_appid,e.info_type,e.msg_type,e.process_status,e.received_at,CAST(a.tenant_id AS CHAR) AS current_tenant_id,a.tenant_bound_at
   FROM callback_event e LEFT JOIN authorizer a ON a.appid=e.authorizer_appid WHERE e.id=? AND e.raw_encrypted<>''`, in.ID)
	case "change_authorizer_ownership":
		view, err = d.one(ctx, `SELECT a.appid,a.nick_name,a.auth_status,CAST(a.tenant_id AS CHAR) AS previous_tenant_id,a.tenant_bound_at,a.updated_at,t.name AS target_tenant,t.updated_at AS target_updated_at
   FROM authorizer a LEFT JOIN tenant t ON t.id=? AND t.status=1 WHERE a.appid=? AND (? IS NULL OR t.id IS NOT NULL)`, in.TenantID, in.AppID, in.TenantID)
	case "adjust_tenant_credits":
		view, err = d.one(ctx, `SELECT t.name,t.status,t.updated_at,CAST(COALESCE(w.available,0) AS CHAR) AS available,CAST(COALESCE(w.frozen,0) AS CHAR) AS frozen,
   CAST(COALESCE(w.charged,0) AS CHAR) AS charged FROM tenant t LEFT JOIN oa_credit_wallet w ON w.tenant_id=t.id WHERE t.id=? AND t.status<>2`, in.TenantID)
	case "reconcile_ai_usage":
		view, err = d.one(ctx, `SELECT t.name,e.operation,e.state,e.appid,CAST(e.held AS CHAR) AS held,e.updated_at FROM oa_credit_entry e JOIN tenant t ON t.id=e.tenant_id
   WHERE e.tenant_id=? AND e.id=? AND e.state='pending' AND t.status<>2`, in.TenantID, in.ID)
	case "update_system_setting":
		view, err = d.one(ctx, `SELECT config_key,config_value,remark,updated_at FROM system_config WHERE singleton IS NULL AND config_key=? AND config_key IN `+systemKeys, in.Key)
	default:
		return nil, nil, ErrTokenInput
	}
	return view, nil, err
}
