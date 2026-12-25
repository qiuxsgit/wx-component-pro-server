package mcp

import "context"

const (
	usageSelect = `SELECT CAST(id AS CHAR) AS id,CAST(tenant_id AS CHAR) AS tenant_id,CAST(actor_id AS CHAR) AS actor_id,appid,
 run_key,round_no,operation,CAST(credit_id AS CHAR) AS credit_id,agent_name,provider_name,model,started_at,finished_at,
 source,cost,input_tokens,output_tokens,cache_hit_tokens,cache_miss_tokens,reasoning_tokens,input_images,output_images FROM oa_ai_usage`
	usageWhere   = ` WHERE started_at>=? AND started_at<? AND (?=0 OR tenant_id=?) AND (?='' OR run_key=?)`
	ledgerSelect = `SELECT CAST(id AS CHAR) AS id,CAST(tenant_id AS CHAR) AS tenant_id,CAST(actor_id AS CHAR) AS actor_id,kind,operation,appid,
 state,CAST(held AS CHAR) AS held,CAST(points AS CHAR) AS points,CAST(available_after AS CHAR) AS available_after,
 deadline_at,created_at,updated_at FROM oa_credit_entry`
)

func (q filters) usageArgs() []any {
	return []any{q.from.UnixMilli(), q.until.UnixMilli(), q.tenantID, q.tenantID, q.runKey, q.runKey}
}

func (d diagnostics) costs(models ModelCatalog) []toolDefinition {
	return []toolDefinition{
		diagnostic("get_credit_settings", readCosts, "", "", func(ctx context.Context, _ filters) (any, error) {
			return d.one(ctx, "SELECT enabled,point_value FROM oa_credit_config WHERE id=-1")
		}),
		diagnostic("get_tenant_credits", readCosts, "tenant_id", "", func(ctx context.Context, q filters) (any, error) {
			return d.one(ctx, `SELECT CAST(t.id AS CHAR) AS tenant_id,w.id IS NOT NULL AS wallet_present,
    CAST(COALESCE(w.available,0) AS CHAR) AS available,CAST(COALESCE(w.frozen,0) AS CHAR) AS frozen,
    CAST(COALESCE(w.charged,0) AS CHAR) AS charged FROM tenant t LEFT JOIN oa_credit_wallet w ON w.tenant_id=t.id WHERE t.id=?`, q.tenantID)
		}),
		diagnostic("list_tenant_credit_ledger", readCosts, "tenant_id", history, func(ctx context.Context, q filters) (any, error) {
			return d.page(ctx, q, true, ledgerSelect+` WHERE tenant_id=? AND created_at>=? AND created_at<? ORDER BY created_at DESC,id DESC`, q.tenantID, q.from.UnixMilli(), q.until.UnixMilli())
		}),
		diagnostic("list_ai_usage", readCosts, "", "tenant_id run_key "+history, func(ctx context.Context, q filters) (any, error) {
			return d.page(ctx, q, true, usageSelect+usageWhere+" ORDER BY started_at DESC,id DESC", q.usageArgs()...)
		}),
		diagnostic("get_ai_usage_detail", readCosts, "id", "", func(ctx context.Context, q filters) (any, error) {
			return d.one(ctx, usageSelect+" WHERE id=?", q.id)
		}),
		diagnostic("get_ai_cost_analysis", readCosts, "", "tenant_id run_key from until", func(ctx context.Context, q filters) (any, error) {
			// A single settlement can cover multiple model rounds. Count each credit entry once.
			summary, err := d.one(ctx, `WITH matched AS (SELECT cost,credit_id,source FROM oa_ai_usage`+usageWhere+`)
   SELECT COUNT(*) AS calls,COUNT(*)-COUNT(cost) AS unknown_count,SUM(cost) AS cost,
   SUM(CASE WHEN source='estimated' THEN cost ELSE 0 END) AS estimated_cost,
   (SELECT COALESCE(SUM(e.points),0) FROM oa_credit_entry e JOIN (SELECT DISTINCT credit_id FROM matched) c
   ON c.credit_id=e.id WHERE e.state='settled') AS charged_points FROM matched`, q.usageArgs()...)
			if err != nil {
				return nil, err
			}
			return map[string]any{"from": q.from, "until": q.until, "summary": summary}, nil
		}),
		diagnostic("list_ai_access_logs", readCosts, "", "tenant_id run_key "+history, func(ctx context.Context, q filters) (any, error) {
			return d.page(ctx, q, true, `SELECT CAST(id AS CHAR) AS id,CAST(tenant_id AS CHAR) AS tenant_id,appid,run_key,round_no,operation,
   agent_name,provider_name,model,started_at,duration_ms,http_status,state,client_request_id FROM oa_ai_model_access`+usageWhere+
				" ORDER BY started_at DESC,id DESC", q.usageArgs()...)
		}),
		diagnostic("get_image_access_detail", readImageAccess, "id", "", func(ctx context.Context, q filters) (any, error) {
			meta, err := d.one(ctx, `SELECT CAST(id AS CHAR) AS id,run_key,operation,model,http_status,request_id,state
   FROM oa_ai_model_access WHERE id=? AND operation IN ('generate_cover','generate_image','query_image')`, q.id)
			if err != nil {
				return nil, err
			}
			detail, err := models.ModelAccessDetail(ctx, q.id)
			if err != nil {
				return nil, err
			}
			detail.ResponseBody = "" // Historical records may include a signed result URL or image.
			return map[string]any{"record": meta, "detail": detail}, nil
		}),
		diagnostic("list_unsettled_ai_jobs", readCosts, "", "tenant_id "+paging, func(ctx context.Context, q filters) (any, error) {
			return d.page(ctx, q, false, ledgerSelect+` WHERE (?=0 OR tenant_id=?) AND state IN ('pending','running') ORDER BY deadline_at,id`, q.tenantID, q.tenantID)
		}),
	}
}
