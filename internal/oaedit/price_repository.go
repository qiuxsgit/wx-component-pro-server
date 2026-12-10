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
	item := PriceVersion{ID: id, PriceInput: normalizePriceInput(input)}
	if err := validatePriceInput(item.PriceInput); err != nil {
		return item, err
	}
	var modelID int64
	if err := r.db.QueryRowContext(ctx, "SELECT id FROM oa_model WHERE id=?", item.ModelID).Scan(&modelID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return item, ErrModelNotFound
		}
		return item, err
	}
	windows, err := json.Marshal(item.Windows)
	if err != nil {
		return item, err
	}
	args := []any{item.ModelID, item.EffectiveAt.Unix(), item.InputMissCost, item.InputHitCost, item.OutputCost, windows, item.Enabled, item.Remark}
	if id == 0 {
		err = r.ids.Insert(ctx, "oa_model_price", func(id int64) error {
			item.ID = id
			_, err := r.db.ExecContext(ctx, `INSERT INTO oa_model_price
				(model_id,effective_at,input_miss_cost,input_hit_cost,output_cost,windows,enabled,remark,id)
				VALUES (?,?,?,?,?,?,?,?,?)`, append(args, id)...)
			return err
		})
		return item, priceWriteError(err)
	}
	result, err := r.db.ExecContext(ctx, `UPDATE oa_model_price SET model_id=?,effective_at=?,input_miss_cost=?,
		input_hit_cost=?,output_cost=?,windows=?,enabled=?,remark=? WHERE id=?`, append(args, id)...)
	if err != nil {
		return item, priceWriteError(err)
	}
	changed, err := result.RowsAffected()
	if err == nil && changed == 0 {
		// MySQL also returns zero for a successful save with identical values.
		err = r.db.QueryRowContext(ctx, "SELECT id FROM oa_model_price WHERE id=?", id).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			err = ErrPriceNotFound
		}
	}
	return item, err
}

func (r *ModelRepository) DeletePrice(ctx context.Context, id int64) error {
	result, err := r.db.ExecContext(ctx, "DELETE FROM oa_model_price WHERE id=?", id)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		return ErrPriceNotFound
	}
	return err
}

func priceWriteError(err error) error {
	var mysqlErr *mysql.MySQLError
	if errors.As(err, &mysqlErr) && mysqlErr.Number == 1062 {
		return ErrPriceConflict
	}
	return err
}

const priceVersionColumns = "id, model_id, effective_at, input_miss_cost, input_hit_cost, output_cost, windows, enabled, remark"

func scanPriceVersion(row interface{ Scan(...any) error }) (PriceVersion, error) {
	var item PriceVersion
	var effective int64
	var windows []byte
	if err := row.Scan(&item.ID, &item.ModelID, &effective, &item.InputMissCost, &item.InputHitCost,
		&item.OutputCost, &windows, &item.Enabled, &item.Remark); err != nil {
		return item, err
	}
	item.EffectiveAt = time.Unix(effective, 0).UTC()
	err := json.Unmarshal(windows, &item.Windows)
	return item, err
}

// PriceAt selects the most recent effective version even if it is disabled.
func (r *ModelRepository) PriceAt(ctx context.Context, modelID int64, at time.Time) (PriceQuote, error) {
	row := r.db.QueryRowContext(ctx, "SELECT "+priceVersionColumns+` FROM oa_model_price
		WHERE model_id=? AND effective_at<=? ORDER BY effective_at DESC LIMIT 1`, modelID, at.Unix())
	version, err := scanPriceVersion(row)
	if errors.Is(err, sql.ErrNoRows) {
		return PriceQuote{}, ErrPriceUnavailable
	}
	if err != nil {
		return PriceQuote{}, err
	}
	return version.quoteAt(at)
}

// PricesDuring returns the current version and versions scheduled before the operation deadline.
func (r *ModelRepository) PricesDuring(ctx context.Context, modelID int64, from, through time.Time) ([]PriceVersion, error) {
	rows, err := r.db.QueryContext(ctx, "SELECT "+priceVersionColumns+` FROM oa_model_price
		WHERE model_id=? AND effective_at<=? AND effective_at>=COALESCE(
			(SELECT MAX(effective_at) FROM oa_model_price WHERE model_id=? AND effective_at<=?), ?
		) ORDER BY effective_at`, modelID, through.Unix(), modelID, from.Unix(), from.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // Read-only query.
	var versions []PriceVersion
	for rows.Next() {
		item, err := scanPriceVersion(rows)
		if err != nil {
			return nil, err
		}
		versions = append(versions, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(versions) == 0 || versions[0].EffectiveAt.After(from) || !versions[0].Enabled {
		return nil, ErrPriceUnavailable
	}
	return versions, nil
}
