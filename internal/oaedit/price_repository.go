package oaedit

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/go-sql-driver/mysql"
)

func (r *ModelRepository) ListPrices(ctx context.Context) ([]PriceVersion, error) {
	rows, err := r.db.QueryContext(ctx, "SELECT "+priceVersionColumns+" FROM oa_model_price ORDER BY effective_at DESC, id DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // Read-only query.
	items := make([]PriceVersion, 0)
	for rows.Next() {
		item, err := scanPriceVersion(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	markCurrentPrices(items, time.Now())
	return items, nil
}

func (r *ModelRepository) SavePrice(ctx context.Context, id int64, input PriceInput) (PriceVersion, error) {
	return r.SavePriceAudited(ctx, id, input, nil)
}

func (r *ModelRepository) SavePriceAudited(ctx context.Context, id int64, input PriceInput, audit ConfigAudit) (PriceVersion, error) {
	item := PriceVersion{ID: id, PriceInput: normalizePriceInput(input)}
	if err := validatePriceInput(item.PriceInput); err != nil {
		return item, err
	}
	windows, err := json.Marshal(item.Windows)
	if err != nil {
		return item, err
	}
	online, err := json.Marshal(onlinePriceConfig{
		Meter: item.Meter, RatedAt: item.RatedAt, ServiceTier: item.ServiceTier, Tiers: item.Tiers,
		ImageLimits: item.ImageLimits, Rates: item.PriceRates,
	})
	if err != nil {
		return item, err
	}
	args := []any{item.ModelID, item.EffectiveAt.Unix(), storedLegacyRate(item.InputMissCost), storedLegacyRate(item.InputHitCost),
		storedLegacyRate(item.OutputCost), windows, item.Enabled, item.Remark, online}
	err = r.aiWrite(ctx, func(tx *sql.Tx) error {
		var modelID int64
		var adapter string
		if err := tx.QueryRowContext(ctx, "SELECT id,image_adapter FROM oa_model WHERE id=?", item.ModelID).Scan(&modelID, &adapter); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrModelNotFound
			}
			return err
		}
		if item.Meter == ImageToken && adapter != "" && !imageAdapters[adapter].tokens {
			return ErrPriceInput
		}
		if id == 0 {
			return r.ids.Insert(ctx, "oa_model_price", func(id int64) error {
				item.ID = id
				_, err := tx.ExecContext(ctx, `INSERT INTO oa_model_price
					(model_id,effective_at,input_miss_cost,input_hit_cost,output_cost,windows,enabled,remark,online_config,id)
					VALUES (?,?,?,?,?,?,?,?,?,?)`, append(args, id)...)
				if err != nil {
					return err
				}
				return recordConfigWrite(tx, audit, id)
			})
		}
		var existing int64
		if err := tx.QueryRowContext(ctx, "SELECT model_id FROM oa_model_price WHERE id=?", id).Scan(&existing); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrPriceNotFound
			}
			return err
		}
		if audit != nil && existing != item.ModelID {
			return ErrPriceNotFound
		}
		_, err := tx.ExecContext(ctx, `UPDATE oa_model_price SET model_id=?,effective_at=?,input_miss_cost=?,
			input_hit_cost=?,output_cost=?,windows=?,enabled=?,remark=?,online_config=? WHERE id=?`, append(args, id)...)
		if err != nil {
			return err
		}
		return recordConfigWrite(tx, audit, item.ID)
	})
	return item, priceWriteError(err)
}

func (r *ModelRepository) DeletePrice(ctx context.Context, id int64) error {
	return r.aiWrite(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, "DELETE FROM oa_model_price WHERE id=?", id)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err == nil && count == 0 {
			return ErrPriceNotFound
		}
		return err
	})
}

func priceWriteError(err error) error {
	var mysqlErr *mysql.MySQLError
	if errors.As(err, &mysqlErr) && mysqlErr.Number == 1062 {
		return ErrPriceConflict
	}
	return err
}

type onlinePriceConfig struct {
	Meter       PriceMeter   `json:"meter,omitempty"`
	RatedAt     PriceTiming  `json:"rated_at,omitempty"`
	ServiceTier string       `json:"service_tier,omitempty"`
	Tiers       []PriceTier  `json:"tiers,omitempty"`
	ImageLimits []ImageLimit `json:"image_limits,omitempty"`
	Rates       PriceRates   `json:"rates"`
}

func storedLegacyRate(rate string) string {
	if !validModelDecimal(rate) {
		return "0"
	}
	return rate
}

const priceVersionColumns = "id, model_id, effective_at, input_miss_cost, input_hit_cost, output_cost, windows, enabled, remark, online_config"

func scanPriceVersion(row interface{ Scan(...any) error }) (PriceVersion, error) {
	var item PriceVersion
	var effective int64
	var windows, online []byte
	if err := row.Scan(&item.ID, &item.ModelID, &effective, &item.InputMissCost, &item.InputHitCost,
		&item.OutputCost, &windows, &item.Enabled, &item.Remark, &online); err != nil {
		return item, err
	}
	item.EffectiveAt = time.Unix(effective, 0).UTC()
	if err := json.Unmarshal(windows, &item.Windows); err != nil {
		return item, err
	}
	if len(online) > 0 {
		var config onlinePriceConfig
		if err := json.Unmarshal(online, &config); err != nil {
			return item, err
		}
		item.Meter, item.RatedAt, item.ServiceTier = config.Meter, config.RatedAt, config.ServiceTier
		item.Tiers, item.ImageLimits = config.Tiers, config.ImageLimits
		if item.IsImage() {
			item.PriceRates = config.Rates
		}
	}
	return item, nil
}

// PriceAt selects the most recent effective version even if it is disabled.
func (r *ModelRepository) PriceAt(ctx context.Context, modelID int64, at time.Time) (PriceQuote, error) {
	version, err := r.PriceVersionAt(ctx, modelID, at)
	if err != nil {
		return PriceQuote{}, err
	}
	return version.quoteAt(at)
}

func (r *ModelRepository) PriceVersionAt(ctx context.Context, modelID int64, at time.Time) (PriceVersion, error) {
	return readPriceVersion(ctx, r.db, modelID, at)
}

func readPriceVersion(ctx context.Context, reader sqlRowReader, modelID int64, at time.Time) (PriceVersion, error) {
	row := reader.QueryRowContext(ctx, "SELECT "+priceVersionColumns+` FROM oa_model_price
		WHERE model_id=? AND effective_at<=? ORDER BY effective_at DESC LIMIT 1`, modelID, at.Unix())
	version, err := scanPriceVersion(row)
	if errors.Is(err, sql.ErrNoRows) {
		return PriceVersion{}, ErrPriceUnavailable
	}
	if err != nil {
		return PriceVersion{}, err
	}
	if !version.Enabled {
		return PriceVersion{}, ErrPriceUnavailable
	}
	return version, nil
}

// ImagePriceAt uses the job's transaction when no wallet stage was created.
func ImagePriceAt(ctx context.Context, tx *sql.Tx, modelID int64, at time.Time) (PriceVersion, error) {
	return readPriceVersion(ctx, tx, modelID, at)
}
