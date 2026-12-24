package aicredit

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

var ErrQuoteChanged = errors.New("图片生成的点数已变化，请重新确认")

type ImageQuote struct {
	Points  int64             `json:"points,string"`
	Exact   bool              `json:"exact"`
	Enabled bool              `json:"enabled"`
	PriceID int64             `json:"price_id,string"`
	Meter   oaedit.PriceMeter `json:"meter"`
}

type ImageBegin struct {
	BeginInput
	Spec            oaedit.ImageSpec
	ConfirmedPoints int64
	ConfirmedQuote  *ImageQuote
}

type ImageDisposition string

const (
	ImageCharge  ImageDisposition = "charge"
	ImageRelease ImageDisposition = "release"
	ImageReview  ImageDisposition = "review"
)

type ImageFinish struct {
	WorkspaceID int64
	EntryID     int64
	Usage       *oaedit.ImageUsage
	Disposition ImageDisposition `json:",omitempty"`
	RequestID   string
	ServiceTier string
	FinishedAt  time.Time
}

func (s *Service) QuoteImage(ctx context.Context, modelID int64, spec oaedit.ImageSpec) (ImageQuote, error) {
	now := time.Now()
	quote, _, _, _, err := s.quoteImageAt(ctx, modelID, spec, now, now.Add(oaedit.TotalTimeout))
	return quote, err
}

func (s *Service) quoteImageAt(ctx context.Context, modelID int64, spec oaedit.ImageSpec, from, until time.Time) (ImageQuote, oaedit.PriceVersion, Config, string, error) {
	var quote ImageQuote
	if !spec.Valid() {
		return quote, oaedit.PriceVersion{}, Config{}, "", ErrInput
	}
	config, err := s.repo.Config(ctx)
	if err != nil {
		return quote, oaedit.PriceVersion{}, Config{}, "", err
	}
	version, err := s.models.PriceVersionAt(ctx, modelID, from)
	if err != nil {
		return quote, version, config, "", err
	}
	if !version.IsImage() || version.ServiceTier != "" {
		return quote, version, config, "", oaedit.ErrPriceUnavailable
	}
	markup, err := s.models.ModelMarkup(ctx, modelID)
	if err != nil {
		return quote, version, config, "", err
	}
	quote = ImageQuote{Enabled: config.Enabled, Exact: !config.Enabled || version.Meter == oaedit.ImageCount, PriceID: version.ID, Meter: version.Meter}
	if !config.Enabled {
		return quote, version, config, markup, nil
	}
	quote.Points, quote.Exact, err = reservedImagePoints(version, spec, from, until, markup, config.PointValue)
	return quote, version, config, markup, err
}

func reservedImagePoints(version oaedit.PriceVersion, spec oaedit.ImageSpec, from, until time.Time, markup, pointValue string) (int64, bool, error) {
	if version.RatedAt != oaedit.RateFinish {
		until = from
	}
	usage := oaedit.ImageUsage{OutputImages: 1}
	if version.Meter == oaedit.ImageToken {
		found := false
		for _, limit := range version.ImageLimits {
			if limit.ImageSpec == spec {
				usage.TextInput, usage.ImageOutput = limit.InputTokens, limit.OutputTokens
				found = true
				break
			}
		}
		if !found {
			return 0, false, oaedit.ErrPriceUnavailable
		}
	}
	var rates []oaedit.PriceRates
	if len(version.Tiers) == 0 {
		rates = append(rates, version.PriceRates)
	}
	for _, tier := range version.Tiers {
		if tier.Pixels.Contains(spec.Pixels()) && tier.ActiveDuring(from, until) &&
			tier.Input.Contains(tier.Input.Cap(usage.TextInput)) && tier.Output.Contains(tier.Output.Cap(usage.ImageOutput)) {
			rates = append(rates, tier.PriceRates)
		}
	}
	if len(rates) == 0 {
		return 0, false, oaedit.ErrPriceUnavailable
	}
	var ceiling int64
	exact := version.Meter == oaedit.ImageCount
	for i, rate := range rates {
		// A classified cached token can cost more than its ordinary input rate.
		rate.TextInputCost = maxDecimal(rate.TextInputCost, rate.CachedTextInputCost)
		points, err := Points([]Charge{{Price: rate, Meter: version.Meter, ImageUsage: &usage}}, markup, pointValue)
		if err != nil {
			return 0, false, err
		}
		if i > 0 && ceiling != points {
			exact = false
		}
		ceiling = max(ceiling, points)
	}
	return ceiling, exact, nil
}

func (s *Service) ImageEntry(ctx context.Context, workspaceID, actorID int64, appID, key, fingerprint string) (Entry, error) {
	return s.repo.checkRequest(ctx, workspaceID, actorID, appID, key, fingerprint)
}

func (s *Service) ImageCreditEntry(ctx context.Context, workspaceID, entryID int64) (Entry, error) {
	return s.repo.Entry(ctx, workspaceID, entryID)
}

func (s *Service) BeginImage(ctx context.Context, in ImageBegin) (Entry, error) {
	return s.beginImageWith(ctx, in, nil)
}

// BeginImageWith freezes the image quote and invokes write in the same wallet transaction.
func (s *Service) BeginImageWith(ctx context.Context, in ImageBegin, write func(*sql.Tx, Entry) error) (Entry, error) {
	return s.beginImageWith(ctx, in, write)
}

func (s *Service) beginImageWith(ctx context.Context, in ImageBegin, write func(*sql.Tx, Entry) error) (Entry, error) {
	existing, err := s.ImageEntry(ctx, in.WorkspaceID, in.ActorID, in.AppID, in.RequestKey, in.Fingerprint)
	if !errors.Is(err, ErrNotFound) {
		return existing, err
	}
	now := time.Now()
	quote, version, config, markup, err := s.quoteImageAt(ctx, in.ModelID, in.Spec, now, in.Deadline)
	if err != nil {
		return Entry{}, err
	}
	if quote.Points != in.ConfirmedPoints || in.ConfirmedQuote != nil && *in.ConfirmedQuote != quote {
		return Entry{}, ErrQuoteChanged
	}
	if err := s.repo.Expire(ctx, in.WorkspaceID); err != nil {
		return Entry{}, err
	}
	if !config.Enabled {
		if write != nil {
			tx, err := s.repo.db.BeginTx(ctx, nil)
			if err != nil {
				return Entry{}, err
			}
			defer tx.Rollback() //nolint:errcheck // No effect after commit.
			if err := write(tx, Entry{}); err != nil {
				return Entry{}, err
			}
			return Entry{}, tx.Commit()
		}
		return Entry{}, nil
	}
	in.PointValue, in.Markup, in.Budget = config.PointValue, markup, quote.Points
	in.Stage = &Stage{
		Operation: in.Operation, StartedAt: now, PriceVersion: &version, ImageSpec: &in.Spec,
		ModelID: in.ModelID, ModelName: in.ModelName, Markup: markup,
		Quote: oaedit.PriceQuote{VersionID: version.ID, EffectiveAt: version.EffectiveAt, Meter: version.Meter},
	}
	// The local async writer persists its attempt in this same transaction.
	if write != nil {
		in.Stage.AsyncImage = 1
	}
	return s.repo.beginWith(ctx, in.BeginInput, write)
}

func imageUsageQuote(version oaedit.PriceVersion, spec oaedit.ImageSpec, started, finished time.Time, serviceTier string, usage *oaedit.ImageUsage) (oaedit.PriceQuote, error) {
	if len(usage.OutputSizes) == 1 {
		spec = usage.OutputSizes[0]
	}
	if !spec.Valid() || len(usage.OutputSizes) > 1 || usage.OutputImages != 1 {
		return oaedit.PriceQuote{}, ErrAmount
	}
	return actualUsageQuote(version, oaedit.PriceRequest{
		StartedAt: started, FinishedAt: finished, ServiceTier: serviceTier, Pixels: spec.Pixels(),
		InputTokens:  usage.TextInput + usage.ImageInput + usage.CachedTextInput + usage.CachedImageInput,
		OutputTokens: usage.ImageOutput + usage.TextOutput,
	}, "")
}

func (s *Service) FinishImage(ctx context.Context, in ImageFinish) error {
	if in.EntryID == 0 {
		return nil
	}
	return s.repo.changeEntry(ctx, in.WorkspaceID, in.EntryID, func(entry *Entry, wallet *Balance) error {
		if len(entry.Stages) != 1 || entry.Stages[0].ImageSpec == nil || entry.Stages[0].PriceVersion == nil {
			return ErrState
		}
		if entry.State != Running {
			return errEntryUnchanged
		}
		finished := in.FinishedAt
		if finished.IsZero() {
			finished = time.Now()
		}
		stage := &entry.Stages[0]
		stage.RequestID, stage.ServiceTier, stage.FinishedAt = in.RequestID, in.ServiceTier, &finished
		if in.Disposition == ImageRelease || in.Disposition == "" && (in.Usage == nil || time.Now().Unix() >= entry.DeadlineAt) {
			return settle(entry, wallet, 0)
		}
		stage.ImageUsage = in.Usage
		if in.Disposition == ImageReview || in.Usage == nil {
			stage.NeedsReview = true
			entry.State = Pending
			return nil
		}
		quote, err := imageUsageQuote(*stage.PriceVersion, *stage.ImageSpec, stage.StartedAt, finished, in.ServiceTier, in.Usage)
		if err != nil {
			stage.NeedsReview = true
			entry.State = Pending
			return nil
		}
		stage.Quote = quote
		points, err := entryPoints(entry)
		if err != nil || points > entry.Held {
			stage.NeedsReview = true
			entry.State = Pending
			return nil
		}
		return settle(entry, wallet, points)
	})
}

type ImageUsageRun struct {
	repo     *Repository
	id       int64
	version  oaedit.PriceVersion
	model    oaedit.SelectedImageModel
	pricedAt time.Time
}

func (s *Service) StartImageUsage(ctx context.Context, jobID, workspaceID, actorID int64, appID, operation string, deadline time.Time, model oaedit.SelectedImageModel, entry Entry) (*ImageUsageRun, error) {
	started := time.Now()
	pricedAt := started
	var version oaedit.PriceVersion
	if len(entry.Stages) == 1 && entry.Stages[0].PriceVersion != nil {
		version, pricedAt = *entry.Stages[0].PriceVersion, entry.Stages[0].StartedAt
	} else {
		var err error
		version, err = s.models.PriceVersionAt(ctx, model.ID, started)
		if err != nil && !errors.Is(err, oaedit.ErrPriceUnavailable) {
			return nil, err
		}
	}
	id, err := s.repo.startUsage(ctx, usageCall{workspaceID: workspaceID, actorID: actorID, creditID: entry.ID, appID: appID,
		runKey: "image-" + strconv.FormatInt(jobID, 10), operation: operation, round: 1, started: started, deadline: deadline,
		providerID: model.ProviderID, providerName: model.ProviderName, model: model.Model, markup: model.Markup})
	if err != nil {
		return nil, err
	}
	return &ImageUsageRun{repo: s.repo, id: id, version: version, model: model, pricedAt: pricedAt}, nil
}

func (run *ImageUsageRun) Finish(ctx context.Context, result oaedit.GeneratedImage, finished time.Time) error {
	receipt := usageReceipt{finished: finished, requestID: result.RequestID, source: "unknown", image: result.Usage}
	if result.Usage != nil {
		receipt.source = "official"
	} else if run.model.Meter == oaedit.ImageCount && len(result.Bytes) > 0 {
		receipt.source, receipt.image = "estimated", &oaedit.ImageUsage{OutputImages: 1}
	}
	if receipt.image != nil && run.version.ID != 0 {
		receipt.quote, _ = imageUsageQuote(run.version, run.model.Spec, run.pricedAt, finished, result.ServiceTier, receipt.image)
	}
	return run.repo.finishUsageRecord(ctx, run.id, receipt)
}

// ClaimAsyncImage is called after the remote job has been persisted and before
// submission. Until then an abandoned reservation can expire normally.
func (s *Service) ClaimAsyncImage(ctx context.Context, workspaceID, entryID int64) error {
	return s.repo.changeEntry(ctx, workspaceID, entryID, func(entry *Entry, _ *Balance) error {
		if entry.State != Running || entry.DeadlineAt <= time.Now().Unix() || len(entry.Stages) != 1 || entry.Stages[0].ImageSpec == nil {
			return ErrState
		}
		if entry.Stages[0].AsyncImage != 0 {
			return ErrAlreadyStarted
		}
		entry.Stages[0].AsyncImage = 1
		return nil
	})
}

// ImageUsageSnapshot lets a later worker finish the original usage record,
// including when workspace charging was disabled at submission.
type ImageUsageSnapshot struct {
	ID      int64
	Started time.Time
	Version oaedit.PriceVersion
}

func (s *Service) TrackImage(ctx context.Context, tx *sql.Tx, jobID int64, in ImageBegin, m oaedit.SelectedImageModel, entry Entry) (ImageUsageSnapshot, error) {
	started := time.Now().UTC()
	var version oaedit.PriceVersion
	if entry.ID != 0 {
		stage := entry.Stages[0]
		version, started = *stage.PriceVersion, stage.StartedAt
	} else {
		var err error
		version, err = oaedit.ImagePriceAt(ctx, tx, m.ID, started)
		if err != nil {
			return ImageUsageSnapshot{}, err
		}
	}
	if in.ConfirmedQuote == nil || version.ID != in.ConfirmedQuote.PriceID {
		return ImageUsageSnapshot{}, ErrQuoteChanged
	}
	id, err := s.repo.startUsageWith(ctx, tx, usageCall{
		workspaceID: in.WorkspaceID, actorID: in.ActorID, creditID: entry.ID, appID: in.AppID,
		runKey: ImageRunKey(jobID), operation: in.Operation, round: 1, started: started, deadline: in.Deadline,
		providerID: m.ProviderID, providerName: m.ProviderName, model: m.Model, markup: m.Markup,
	})
	return ImageUsageSnapshot{ID: id, Started: started, Version: version}, err
}

func ImageRunKey(jobID int64) string { return "image-job-" + strconv.FormatInt(jobID, 10) }

func (s *Service) CompleteImageUsage(ctx context.Context, u ImageUsageSnapshot, m oaedit.SelectedImageModel, in ImageFinish, reported bool) error {
	if !reported {
		// Delivery count supports wallet settlement, not an upstream cost estimate.
		return s.repo.finishUsageRecord(ctx, u.ID, usageReceipt{finished: in.FinishedAt, requestID: in.RequestID, source: "unknown", image: in.Usage})
	}
	run := ImageUsageRun{repo: s.repo, id: u.ID, version: u.Version, model: m, pricedAt: u.Started}
	return run.Finish(ctx, oaedit.GeneratedImage{RequestID: in.RequestID, ServiceTier: in.ServiceTier, Usage: in.Usage}, in.FinishedAt)
}
