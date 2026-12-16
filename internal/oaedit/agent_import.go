package oaedit

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"strings"
)

// ImportLegacy provisions the existing environment-only configuration during release cutover.
func (r *AgentRepository) ImportLegacy(ctx context.Context, endpoint, model, key string) (bool, error) {
	if !validUpstreamModel(model) {
		return false, ErrAgentInput
	}
	if _, _, err := parseModelEndpoint(endpoint, r.models.trustedEndpoint); err != nil {
		return false, err
	}
	ciphertext, err := r.models.sealKey(key)
	if err != nil {
		return false, err
	}
	base := strings.TrimSuffix(strings.TrimRight(endpoint, "/"), chatPath)
	imported := false
	err = r.models.aiWrite(ctx, func(tx *sql.Tx) error {
		var done bool
		if err := tx.QueryRowContext(ctx, `SELECT legacy_seed_done OR EXISTS(SELECT 1 FROM oa_ai_agent)
			FROM oa_ai_role WHERE id=?`, OfficialEditor).Scan(&done); err != nil || done {
			return err
		}
		var providerID int64
		if err := r.models.ids.Insert(ctx, "oa_ai_provider", func(id int64) error {
			providerID = id
			_, err := tx.ExecContext(ctx, `INSERT INTO oa_ai_provider (id,name,base_url,protocol,key_enc,legacy_endpoint) VALUES (?,?,?,?,?,?)`,
				id, "部署网关 #"+strconv.FormatInt(id, 10), base, openAIProtocol, ciphertext, endpoint)
			return err
		}); err != nil {
			return err
		}
		for _, role := range agentRoles {
			if role.operation == "chat" {
				continue
			} // 对话由管理员单独配置。
			if err := importLegacyAgent(ctx, tx, role, providerID, model); err != nil {
				return err
			}
		}
		imported = true
		return nil
	})
	return imported && err == nil, err
}

func importLegacyAgent(ctx context.Context, tx *sql.Tx, role agentRoleOption, providerID int64, model string) error {
	id := int64(role.id) - 10
	seeded, err := hasRoleSeed(ctx, tx, role.seed)
	if err != nil {
		return err
	}
	if seeded {
		rules, _ := json.Marshal(role.seed.rules)
		_, err = tx.ExecContext(ctx, `INSERT INTO oa_ai_agent
			(id,role_id,name,provider_id,model,model_name,persona_id,work_id,rule_ids,skill_ids)
			VALUES (?,?,?,?,?,?,?,?,?,JSON_ARRAY(?))`,
			id, role.id, "默认"+role.label, providerID, model, model, role.seed.persona, role.seed.work, string(rules), role.seed.skill)
	} else {
		// Databases seeded before the per-role prompts keep the shared legacy set.
		_, err = tx.ExecContext(ctx, `INSERT INTO oa_ai_agent
			(id,role_id,name,provider_id,model,model_name,persona_id,work_id,rule_ids,skill_ids)
			VALUES (?,?,?,?,?,?,-1,-2,COALESCE((SELECT JSON_ARRAYAGG(id) FROM oa_prompt WHERE kind='rule' AND content IS NOT NULL),JSON_ARRAY()),JSON_ARRAY(?))`,
			id, role.id, "默认"+role.label, providerID, model, model, role.skillID)
	}
	if err != nil {
		return err
	}
	item, err := scanAgent(tx.QueryRowContext(ctx, agentSelect+` WHERE a.id=?`, id))
	if err != nil {
		return err
	}
	prompts, err := readAgentPrompts(ctx, tx, item)
	if err != nil {
		return err
	}
	if err := validateAgentLength(prompts, role.operation); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE oa_ai_role SET active_agent_id=?,legacy_seed_done=1 WHERE id=?`, id, role.id)
	return err
}

func hasRoleSeed(ctx context.Context, tx *sql.Tx, seed agentSeed) (bool, error) {
	ids := append([]any{seed.persona, seed.work, seed.skill}, toAny(seed.rules)...)
	var found int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM oa_prompt WHERE content IS NOT NULL AND id IN (?`+
		strings.Repeat(",?", len(ids)-1)+`)`, ids...).Scan(&found)
	return found == len(ids), err
}

func toAny(ids []int64) []any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = id
	}
	return out
}
