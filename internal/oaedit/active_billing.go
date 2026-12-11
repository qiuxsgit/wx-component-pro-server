package oaedit

import (
	"context"
	"database/sql"
)

// LockAgentConfiguration serializes billing changes with agent and model edits.
func LockAgentConfiguration(ctx context.Context, tx *sql.Tx) error {
	var role AgentRole
	return tx.QueryRowContext(ctx, `SELECT id FROM oa_ai_role WHERE id=? FOR UPDATE`, OfficialEditor).Scan(&role)
}

// CheckActiveAgentBilling checks active models against the billing setting in this transaction.
func CheckActiveAgentBilling(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT a.provider_id,a.model
		FROM oa_ai_role r JOIN oa_ai_agent a ON a.id=r.active_agent_id`)
	if err != nil {
		return err
	}
	defer rows.Close() //nolint:errcheck // Read-only cursor.
	type binding struct {
		provider int64
		model    string
	}
	var active []binding
	for rows.Next() {
		var item binding
		if err := rows.Scan(&item.provider, &item.model); err != nil {
			return err
		}
		active = append(active, item)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, item := range active {
		if err := checkAgentBilling(ctx, tx, item.provider, item.model); err != nil {
			return err
		}
	}
	return nil
}
