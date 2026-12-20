package oaedit

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"time"
)

const imageModelSlot = -10

type SelectedImageModel struct {
	ID                int64
	ProviderID        int64
	ProviderName      string
	Name              string
	Model             string
	Markup            string
	Platform          string
	BaseURL           string
	WebhookConfigured bool
	Endpoint          string       `json:"-"`
	Key               string       `json:"-"`
	HTTPClient        *http.Client `json:"-"`
	Spec              ImageSpec
	InputTokens       int64
	OutputTokens      int64
	Meter             PriceMeter
}

func (r *ModelRepository) ImageModelID(ctx context.Context) (*int64, error) {
	var modelID *int64
	err := r.db.QueryRowContext(ctx, `SELECT model_id FROM oa_model_selection WHERE id=?`, imageModelSlot).Scan(&modelID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return modelID, err
}

func (r *ModelRepository) SaveImageModel(ctx context.Context, modelID *int64) error {
	return r.aiWrite(ctx, func(tx *sql.Tx) error {
		if modelID != nil {
			var providerID int64
			err := tx.QueryRowContext(ctx, `SELECT provider_id FROM oa_model WHERE id=?`, *modelID).Scan(&providerID)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrModelNotFound
			}
			if err != nil {
				return err
			}
			if _, err := readProvider(ctx, tx, providerID); err != nil {
				return err
			}
			if _, err := readImagePrice(ctx, tx, *modelID); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO oa_model_selection (id,model_id) VALUES (?,?)
			ON DUPLICATE KEY UPDATE model_id=?`, imageModelSlot, modelID, modelID)
		return err
	})
}

func readImagePrice(ctx context.Context, reader sqlRowReader, modelID int64) (PriceVersion, error) {
	price, err := readPriceVersion(ctx, reader, modelID, time.Now())
	if err != nil {
		return PriceVersion{}, err
	}
	if !price.IsImage() || price.ServiceTier != "" {
		return PriceVersion{}, ErrPriceUnavailable
	}
	return price, nil
}

func (r *ModelRepository) ModelMarkup(ctx context.Context, modelID int64) (string, error) {
	var markup string
	err := r.db.QueryRowContext(ctx, `SELECT markup FROM oa_model WHERE id=?`, modelID).Scan(&markup)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrModelNotFound
	}
	return markup, err
}

func (r *ModelRepository) ImageModel(ctx context.Context) (SelectedImageModel, error) {
	var out SelectedImageModel
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return out, err
	}
	defer tx.Rollback() //nolint:errcheck // Read-only snapshot.
	var providerID int64
	err = tx.QueryRowContext(ctx, `SELECT m.id,m.name,m.model,m.markup,m.provider_id FROM oa_model_selection s
		JOIN oa_model m ON m.id=s.model_id WHERE s.id=?`, imageModelSlot).
		Scan(&out.ID, &out.Name, &out.Model, &out.Markup, &providerID)
	if errors.Is(err, sql.ErrNoRows) {
		return out, ErrModelNotFound
	}
	if err != nil {
		return out, err
	}
	price, err := readImagePrice(ctx, tx, out.ID)
	if err != nil {
		return out, err
	}
	provider, err := readProvider(ctx, tx, providerID)
	if err != nil {
		return out, err
	}
	out.ProviderID, out.ProviderName = providerID, provider.Name
	out.Platform = provider.Platform
	out.BaseURL = provider.BaseURL
	out.WebhookConfigured = provider.WebhookSecretConfigured
	out.Meter = price.Meter
	out.Spec = ImageSpec{Width: 1536, Height: 1024, Quality: "medium"}
	if len(price.ImageLimits) > 0 {
		out.Spec = price.ImageLimits[0].ImageSpec
		out.InputTokens = price.ImageLimits[0].InputTokens
		out.OutputTokens = price.ImageLimits[0].OutputTokens
	}
	out.Endpoint, err = url.JoinPath(provider.BaseURL, "images/generations")
	if err != nil {
		return out, ErrModelEndpoint
	}
	out.HTTPClient, err = r.providerClient(out.Endpoint)
	if err != nil {
		return out, err
	}
	client := *out.HTTPClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	out.HTTPClient = &client
	out.Key, err = r.box.Open(provider.key)
	return out, err
}

func (r *ModelRepository) ImageFragments(ctx context.Context) (map[string]string, error) {
	return ReadFragments(ctx, r.db, "image")
}
