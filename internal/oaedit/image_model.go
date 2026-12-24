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
	Adapter           string
	Platform          string `json:"-"`
	BaseURL           string
	WebhookConfigured bool `json:"-"`
	downloadClient    *http.Client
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
	return r.SaveImageModelAudited(ctx, modelID, nil)
}

func (r *ModelRepository) SaveImageModelAudited(ctx context.Context, modelID *int64, audit ConfigAudit) error {
	return r.aiWrite(ctx, func(tx *sql.Tx) error {
		if modelID != nil {
			if _, err := r.readImageModel(ctx, tx, *modelID); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO oa_model_selection (id,model_id) VALUES (?,?)
			ON DUPLICATE KEY UPDATE model_id=?`, imageModelSlot, modelID, modelID)
		if err != nil {
			return err
		}
		id := int64(imageModelSlot)
		if modelID != nil {
			id = *modelID
		}
		return recordConfigWrite(tx, audit, id)
	})
}

func readImagePrice(ctx context.Context, reader sqlRowReader, modelID int64, at time.Time) (PriceVersion, error) {
	price, err := readPriceVersion(ctx, reader, modelID, at)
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
	var id int64
	err = tx.QueryRowContext(ctx, `SELECT model_id FROM oa_model_selection WHERE id=? AND model_id IS NOT NULL`, imageModelSlot).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return out, ErrModelNotFound
	}
	if err != nil {
		return out, err
	}
	return r.readImageModel(ctx, tx, id)
}

func (r *ModelRepository) readImageModel(ctx context.Context, tx *sql.Tx, id int64) (SelectedImageModel, error) {
	var out SelectedImageModel
	err := tx.QueryRowContext(ctx, `SELECT id,name,model,markup,provider_id,image_adapter FROM oa_model WHERE id=?`, id).
		Scan(&out.ID, &out.Name, &out.Model, &out.Markup, &out.ProviderID, &out.Adapter)
	if errors.Is(err, sql.ErrNoRows) {
		return out, ErrModelNotFound
	}
	if err != nil {
		return out, err
	}
	now := time.Now()
	price, err := readImagePrice(ctx, tx, out.ID, now)
	if err != nil {
		return out, err
	}
	provider, err := readProvider(ctx, tx, out.ProviderID)
	if err != nil {
		return out, err
	}
	out.ProviderName = provider.Name
	out.BaseURL = provider.BaseURL
	if !out.applyImagePrice(price, now) {
		return out, ErrPriceUnavailable
	}
	return r.connectImage(out, provider.key)
}

func (out *SelectedImageModel) applyImagePrice(price PriceVersion, now time.Time) bool {
	out.Meter = price.Meter
	out.Spec = ImageSpec{Width: 1536, Height: 1024, Quality: "medium"}
	if len(price.ImageLimits) > 0 {
		out.Spec = price.ImageLimits[0].ImageSpec
		out.InputTokens = price.ImageLimits[0].InputTokens
		out.OutputTokens = price.ImageLimits[0].OutputTokens
	}
	return out.validImageConfig() && out.hasImagePrice(price, now)
}

// Match the same range of possible charges as the wallet reservation. The
// provider can report the service tier only once the request has completed.
func (m SelectedImageModel) hasImagePrice(price PriceVersion, at time.Time) bool {
	var input, output int64
	if m.Meter == ImageToken {
		if m.InputTokens <= 0 || m.OutputTokens <= 0 || m.Spec.Quality == "" {
			return false
		}
		input, output = m.InputTokens, m.OutputTokens
	}
	if len(price.Tiers) == 0 {
		return true
	}
	until := at
	if price.RatedAt == RateFinish {
		until = at.Add(TotalTimeout)
	}
	for _, tier := range price.Tiers {
		if tier.Pixels.Contains(m.Spec.Pixels()) && tier.ActiveDuring(at, until) &&
			tier.Input.Contains(tier.Input.Cap(input)) && tier.Output.Contains(tier.Output.Cap(output)) {
			return true
		}
	}
	return false
}

func (r *ModelRepository) connectImage(out SelectedImageModel, encrypted string) (SelectedImageModel, error) {
	var err error
	out.Endpoint, err = url.JoinPath(out.BaseURL, "images/generations")
	if err != nil {
		return out, ErrModelEndpoint
	}
	out.downloadClient = r.publicClient
	out.HTTPClient, err = r.providerClient(out.Endpoint)
	if err != nil {
		return out, err
	}
	out.Key, err = r.box.Open(encrypted)
	if err == nil && out.Key == "" {
		err = ErrModelKeyRequired
	}
	return out, err
}

func (r *ModelRepository) ImageFragments(ctx context.Context) (map[string]string, error) {
	return ReadFragments(ctx, r.db, "image")
}

// ImagePriceIssue reports selector eligibility without opening provider credentials.
func (m ModelBilling) ImagePriceIssue(price *PriceVersion, at time.Time) string {
	if m.ImageAdapter == nil || !knownImageAdapter(*m.ImageAdapter) {
		return "adapter_disabled"
	}
	if price == nil {
		return "no_effective_price"
	}
	if !price.Enabled {
		return "price_disabled"
	}
	if !price.IsImage() || price.ServiceTier != "" {
		return "not_image_price"
	}
	if price.Meter == ImageToken && !imageAdapters[*m.ImageAdapter].tokens {
		return "requires_image_count"
	}
	model := SelectedImageModel{Adapter: *m.ImageAdapter}
	if !model.applyImagePrice(*price, at) {
		return "no_matching_image_spec"
	}
	return ""
}
