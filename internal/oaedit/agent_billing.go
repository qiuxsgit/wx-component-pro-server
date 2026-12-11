package oaedit

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

type ModelBillingInput struct {
	ProviderID int64         `json:"provider_id,string"`
	Model      string        `json:"model"`
	Name       string        `json:"model_name"`
	Markup     string        `json:"markup"`
	Limits     BillingLimits `json:"billing_limits"`
	Image      bool          `json:"image,omitempty"`
}

type ModelBilling struct {
	ModelBillingInput
	ID           int64  `json:"id,string"`
	ProviderName string `json:"provider_name"`
}

func (r *ModelRepository) ListModelBilling(ctx context.Context) ([]ModelBilling, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT m.id,m.provider_id,p.name,m.model,m.name,m.markup,
		COALESCE(m.billing_input_limit,0),m.billing_output_limit,m.billing_output_field
		FROM oa_model m JOIN oa_ai_provider p ON p.id=m.provider_id ORDER BY p.name,m.name,m.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // Read-only cursor.
	out := []ModelBilling{}
	for rows.Next() {
		var item ModelBilling
		if err := rows.Scan(&item.ID, &item.ProviderID, &item.ProviderName, &item.Model, &item.Name, &item.Markup,
			&item.Limits.InputLimit, &item.Limits.OutputLimit, &item.Limits.OutputField); err != nil {
			return nil, err
		}
		item.Image = item.Limits == (BillingLimits{})
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r *ModelRepository) SaveModelBilling(ctx context.Context, in ModelBillingInput) (ModelBilling, error) {
	in.Name, in.Model, in.Markup = strings.TrimSpace(in.Name), strings.TrimSpace(in.Model), strings.TrimSpace(in.Markup)
	if in.Name == "" {
		in.Name = in.Model
	}
	in.Name = limitRunes(in.Name, 40)
	out := ModelBilling{ModelBillingInput: in}
	if in.ProviderID == 0 || !validUpstreamModel(in.Model) {
		return out, ErrModelInput
	}
	if !validModelDecimal(in.Markup) || strings.HasPrefix(in.Markup, "0") {
		return out, ErrModelPrice
	}
	if in.Image && in.Limits != (BillingLimits{}) || !in.Image && !in.Limits.Configured() {
		return out, ErrModelBilling
	}
	err := r.aiWrite(ctx, func(tx *sql.Tx) error {
		p, err := readProvider(ctx, tx, in.ProviderID)
		if err != nil {
			return err
		}
		out.ProviderName = p.Name
		selected, err := readAgentBilling(ctx, tx, in.ProviderID, in.Model)
		args := []any{in.Name, in.Markup, in.Limits.InputLimit, in.Limits.OutputLimit, in.Limits.OutputField}
		if errors.Is(err, ErrModelNotFound) {
			return r.ids.Insert(ctx, "oa_model", func(id int64) error {
				out.ID = id
				_, err := tx.ExecContext(ctx, `INSERT INTO oa_model
					(name,markup,billing_input_limit,billing_output_limit,billing_output_field,id,provider_id,model,input_cost,output_cost,legacy_prices_migrated)
					VALUES (?,?,?,?,?,?,?,?,0,0,1)`, append(args, id, in.ProviderID, in.Model)...)
				return err
			})
		}
		if err != nil {
			return err
		}
		out.ID = selected.ID
		_, err = tx.ExecContext(ctx, `UPDATE oa_model SET name=?,markup=?,billing_input_limit=?,billing_output_limit=?,billing_output_field=? WHERE id=?`, append(args, selected.ID)...)
		return err
	})
	return out, err
}

func readAgentBilling(ctx context.Context, reader sqlRowReader, providerID int64, model string) (SelectedModel, error) {
	var selected SelectedModel
	err := reader.QueryRowContext(ctx, `SELECT id,name,markup,COALESCE(billing_input_limit,0),billing_output_limit,billing_output_field
		FROM oa_model WHERE provider_id=? AND model=?`, providerID, model).Scan(&selected.ID, &selected.Name, &selected.Markup,
		&selected.BillingLimits.InputLimit, &selected.BillingLimits.OutputLimit, &selected.BillingLimits.OutputField)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrModelNotFound
	}
	return selected, err
}

func checkAgentBilling(ctx context.Context, tx *sql.Tx, providerID int64, model string) error {
	var enabled bool
	if err := tx.QueryRowContext(ctx, `SELECT enabled FROM oa_credit_config WHERE id=-1`).Scan(&enabled); err != nil || !enabled {
		return err
	}
	selected, err := readAgentBilling(ctx, tx, providerID, model)
	if errors.Is(err, ErrModelNotFound) {
		return ErrAgentBilling
	}
	if err != nil {
		return err
	}
	if !selected.BillingLimits.Configured() {
		return ErrAgentBilling
	}
	price, err := readPriceVersion(ctx, tx, selected.ID, time.Now())
	if errors.Is(err, ErrPriceUnavailable) {
		return ErrAgentBilling
	}
	if err != nil {
		return err
	}
	if price.IsImage() {
		return ErrAgentBilling
	}
	return nil
}
