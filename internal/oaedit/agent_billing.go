package oaedit

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

type ModelBillingInput struct {
	// Omission keeps the existing adapter on markup-only edits. An empty string disables it.
	ImageAdapter *string `json:"image_adapter"`
	ProviderID   int64   `json:"provider_id,string"`
	Model        string  `json:"model"`
	Name         string  `json:"model_name"`
	Markup       string  `json:"markup"`
}

type ModelBilling struct {
	ModelBillingInput
	ID           int64  `json:"id,string"`
	ProviderName string `json:"provider_name"`
}

func (r *ModelRepository) ListModelBilling(ctx context.Context) ([]ModelBilling, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT m.id,m.provider_id,p.name,m.model,m.name,m.markup,m.image_adapter
		FROM oa_model m JOIN oa_ai_provider p ON p.id=m.provider_id ORDER BY p.name,m.name,m.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // Read-only cursor.
	out := []ModelBilling{}
	for rows.Next() {
		var item ModelBilling
		if err := rows.Scan(&item.ID, &item.ProviderID, &item.ProviderName, &item.Model, &item.Name, &item.Markup, &item.ImageAdapter); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r *ModelRepository) SaveModelBilling(ctx context.Context, in ModelBillingInput) (ModelBilling, error) {
	return r.SaveModelBillingAudited(ctx, in, nil)
}

func (r *ModelRepository) SaveModelBillingAudited(ctx context.Context, in ModelBillingInput, audit ConfigAudit) (ModelBilling, error) {
	keepName := strings.TrimSpace(in.Name) == ""
	in.Name, in.Model, in.Markup = strings.TrimSpace(in.Name), strings.TrimSpace(in.Model), strings.TrimSpace(in.Markup)
	if in.Name == "" {
		in.Name = in.Model
	}
	in.Name = limitRunes(in.Name, 40)
	out := ModelBilling{ModelBillingInput: in}
	if in.ImageAdapter != nil && *in.ImageAdapter != "" && !knownImageAdapter(*in.ImageAdapter) {
		return out, ErrModelInput
	}
	if in.ProviderID == 0 || !validUpstreamModel(in.Model) {
		return out, ErrModelInput
	}
	if !validModelDecimal(in.Markup) || strings.HasPrefix(in.Markup, "0") {
		return out, ErrModelPrice
	}
	err := r.aiWrite(ctx, func(tx *sql.Tx) error {
		p, err := readProvider(ctx, tx, in.ProviderID)
		if err != nil {
			return err
		}
		out.ProviderName = p.Name
		selected, err := readAgentBilling(ctx, tx, in.ProviderID, in.Model)
		if errors.Is(err, ErrModelNotFound) {
			if out.ImageAdapter == nil {
				out.ImageAdapter = new(string)
			}
			return r.ids.Insert(ctx, "oa_model", func(id int64) error {
				out.ID = id
				_, err := tx.ExecContext(ctx, `INSERT INTO oa_model
					(name,markup,id,provider_id,model,input_cost,output_cost,legacy_prices_migrated,image_adapter)
					VALUES (?,?,?,?,?,0,0,1,?)`, in.Name, in.Markup, id, in.ProviderID, in.Model, out.ImageAdapter)
				if err != nil {
					return err
				}
				return recordConfigWrite(tx, audit, id)
			})
		}
		if err != nil {
			return err
		}
		out.ID = selected.ID
		if keepName {
			out.Name = selected.Name
		}
		if out.ImageAdapter == nil {
			if err := tx.QueryRowContext(ctx, "SELECT image_adapter FROM oa_model WHERE id=?", selected.ID).Scan(&out.ImageAdapter); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE oa_model SET name=?,markup=?,image_adapter=? WHERE id=?`, out.Name, in.Markup, out.ImageAdapter, selected.ID)
		if err != nil {
			return err
		}
		return recordConfigWrite(tx, audit, out.ID)
	})
	return out, err
}

func readAgentBilling(ctx context.Context, reader sqlRowReader, providerID int64, model string) (SelectedModel, error) {
	var selected SelectedModel
	err := reader.QueryRowContext(ctx, `SELECT id,name,markup FROM oa_model WHERE provider_id=? AND model=?`,
		providerID, model).Scan(&selected.ID, &selected.Name, &selected.Markup)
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
