package mcp

import (
	"context"
	"unicode/utf8"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

func (d diagnostics) prompts() []toolDefinition {
	const permission = readAgentDiagnostics
	const versionFrom = ` FROM oa_prompt p JOIN oa_prompt_version v ON v.prompt_id=p.id WHERE p.content IS NOT NULL AND p.id=?`
	return []toolDefinition{
		diagnostic("diagnose_ai_config", permission, "", "", func(ctx context.Context, _ filters) (any, error) {
			return d.rows(ctx, `SELECT CAST(r.id AS CHAR) AS role_id,CAST(r.active_agent_id AS CHAR) AS active_agent_id,
    a.name,a.model,a.version,p.id IS NOT NULL AS provider_present,COALESCE(p.key_enc<>'',0) AS key_configured,
    m.id IS NOT NULL AS billing_configured FROM oa_ai_role r LEFT JOIN oa_ai_agent a ON a.id=r.active_agent_id AND a.role_id=r.id
    LEFT JOIN oa_ai_provider p ON p.id=a.provider_id LEFT JOIN oa_model m ON m.provider_id=a.provider_id AND m.model=a.model ORDER BY r.id`)
		}),
		diagnostic("validate_ai_agent", permission, "id", "", func(ctx context.Context, q filters) (any, error) {
			prompt, err := oaedit.PreviewAgentPrompt(ctx, d.db, q.id)
			if err != nil {
				return nil, err
			}
			return map[string]any{"prompt_valid": true, "base_characters": utf8.RuneCountInString(prompt)}, nil
		}),
		diagnostic("preview_ai_agent_prompt", permission, "id", "", func(ctx context.Context, q filters) (any, error) {
			prompt, err := oaedit.PreviewAgentPrompt(ctx, d.db, q.id)
			if err != nil {
				return nil, err
			}
			return map[string]any{"base_prompt": prompt}, nil
		}),
		diagnostic("list_ai_prompt_versions", permission, "id", paging, func(ctx context.Context, q filters) (any, error) {
			return d.page(ctx, q, false, `SELECT p.name,v.version,v.created_at,v.id=p.current_version_id AS is_current,CHAR_LENGTH(v.content) AS characters`+versionFrom+" ORDER BY v.version DESC", q.id)
		}),
		diagnostic("get_ai_prompt_version", permission, "id version", "", func(ctx context.Context, q filters) (any, error) {
			return d.one(ctx, `SELECT p.name,v.version,v.content,v.created_at`+versionFrom+" AND v.version=?", q.id, q.version)
		}),
		diagnostic("diff_ai_prompt_versions", permission, "id version other_version", "", func(ctx context.Context, q filters) (any, error) {
			var before, after string
			err := d.db.QueryRowContext(ctx, `SELECT a.content,b.content FROM oa_prompt p JOIN oa_prompt_version a ON a.prompt_id=p.id
   JOIN oa_prompt_version b ON b.prompt_id=p.id WHERE p.content IS NOT NULL AND p.id=? AND a.version=? AND b.version=?`, q.id, q.version, q.otherVersion).Scan(&before, &after)
			if err != nil {
				return nil, err
			}
			return promptDifference(before, after), nil
		}),
		diagnostic("get_ai_prompt_references", permission, "id", paging, func(ctx context.Context, q filters) (any, error) {
			return d.page(ctx, q, false, `SELECT CAST(a.id AS CHAR) AS id,a.name,a.version FROM oa_ai_agent a JOIN oa_prompt p ON p.id=?
   WHERE p.content IS NOT NULL AND ((p.kind IN ('common','output','tool','scene') AND
   (p.stage='all' OR p.stage='writing' AND a.role_id IN (-1,-3) OR p.stage=CASE a.role_id
   WHEN -1 THEN 'write' WHEN -2 THEN 'format' WHEN -3 THEN 'continue' WHEN -4 THEN 'review' WHEN -5 THEN 'chat' END))
   OR a.persona_id=p.id OR a.work_id=p.id OR JSON_CONTAINS(a.rule_ids,CAST(p.id AS JSON))
   OR JSON_CONTAINS(a.skill_ids,CAST(p.id AS JSON))) ORDER BY a.name,a.id`, q.id)
		}),
	}
}

// Report the changed span after trimming the common prefix and suffix.
func promptDifference(before, after string) map[string]any {
	a, b := []rune(before), []rune(after)
	start := 0
	for start < len(a) && start < len(b) && a[start] == b[start] {
		start++
	}
	endA, endB := len(a), len(b)
	for endA > start && endB > start && a[endA-1] == b[endB-1] {
		endA--
		endB--
	}
	return map[string]any{"changed": before != after, "start_character": start, "before": string(a[start:endA]), "after": string(b[start:endB])}
}
