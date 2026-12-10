package oaedit

import (
	"context"
	"database/sql"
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
	if _, err := tx.ExecContext(ctx, `INSERT INTO oa_ai_agent
		(id,role_id,name,provider_id,model,model_name,persona_id,work_id,rule_ids,skill_ids)
		VALUES (?,?,?,?,?,?,-1,-2,COALESCE((SELECT JSON_ARRAYAGG(id) FROM oa_prompt WHERE kind='rule' AND content IS NOT NULL),JSON_ARRAY()),JSON_ARRAY(?))`,
		id, role.id, "默认"+role.label, providerID, model, model, role.skillID); err != nil {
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
