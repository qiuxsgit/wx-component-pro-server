package aicredit

import (
	"context"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

// SaveConfig retains the existing switch when an older administrator sends only a point value.
func (r *Repository) SaveConfig(ctx context.Context, value string, enabled *bool) (before, after Config, err error) {
	units, valid := oaedit.DecimalUnits(value)
	if !valid || units <= 0 {
		return before, after, ErrAmount
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return before, after, err
	}
	defer tx.Rollback() //nolint:errcheck // Successful commit ends the transaction.
	if err := oaedit.LockAgentConfiguration(ctx, tx); err != nil {
		return before, after, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT enabled,point_value FROM oa_credit_config WHERE id=-1 FOR UPDATE`).
		Scan(&before.Enabled, &before.PointValue); err != nil {
		return before, after, err
	}
	after = Config{Enabled: before.Enabled, PointValue: value}
	if enabled != nil {
		after.Enabled = *enabled
	}
	if _, err := tx.ExecContext(ctx, `UPDATE oa_credit_config SET enabled=?,point_value=? WHERE id=-1`, after.Enabled, value); err != nil {
		return before, after, err
	}
	if after.Enabled && !before.Enabled {
		if err := oaedit.CheckActiveAgentBilling(ctx, tx); err != nil {
			return before, after, err
		}
	}
	return before, after, tx.Commit()
}
