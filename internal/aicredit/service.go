package aicredit

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"regexp"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

var (
	ErrUnavailable = errors.New("公众号 AI 计费暂未配置")
	runKeyPattern  = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

const settlementWriteTimeout = 5 * time.Second

// A canceled request may still need two writes, one for usage and one for settlement.
const SettlementRetryDelay = 2 * settlementWriteTimeout

type Service struct {
	repo   *Repository
	models *oaedit.ModelRepository
}

func NewService(repo *Repository, models *oaedit.ModelRepository) *Service {
	return &Service{repo: repo, models: models}
}

type RunRequest struct {
	Selected    *oaedit.SelectedModel
	StageModels map[string]oaedit.SelectedModel
	WorkspaceID int64
	ActorID     int64
	AppID       string
	Key         string
	Request     oaedit.Request
}

type Run struct {
	service *Service
	entry   Entry
	steps   []pricedStep
	next    int
}

type pricedStep struct {
	name    string
	model   oaedit.SelectedModel
	version oaedit.PriceVersion
}

func (s *Service) Prepare(ctx context.Context, in RunRequest) (*Run, error) {
	config, err := s.repo.Config(ctx)
	if err != nil || !config.Enabled {
		return nil, err
	}
	if !runKeyPattern.MatchString(in.Key) {
		return nil, ErrInput
	}
	if err := s.repo.Expire(ctx, in.WorkspaceID); err != nil {
		return nil, err
	}
	payload, err := json.Marshal(in.Request)
	if err != nil {
		return nil, err
	}
	hash := sha256.Sum256(payload)
	fingerprint := hex.EncodeToString(hash[:])
	if _, err := s.repo.checkRequest(ctx, in.WorkspaceID, in.ActorID, in.AppID, in.Key, fingerprint); !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	now := time.Now()
	deadline := now.Add(oaedit.TotalTimeout + 15*time.Second)
	steps, upper, err := s.priceSteps(ctx, in, now, deadline)
	if err != nil {
		return nil, err
	}
	selected := steps[0].model
	budget, err := Points(upper, selected.Markup, config.PointValue)
	if err != nil {
		return nil, err
	}
	entry, err := s.repo.Begin(ctx, BeginInput{
		WorkspaceID: in.WorkspaceID, ActorID: in.ActorID, AppID: in.AppID, RequestKey: in.Key,
		Fingerprint: fingerprint, ModelID: selected.ID, ModelName: selected.Name,
		Operation: in.Request.Operation, PointValue: config.PointValue, Markup: selected.Markup,
		Budget: budget, Deadline: deadline,
	})
	if err != nil {
		return nil, err
	}
	return &Run{service: s, entry: entry, steps: steps}, nil
}

func (s *Service) priceSteps(ctx context.Context, in RunRequest, now, deadline time.Time) ([]pricedStep, []Charge, error) {
	names := []string{in.Request.Operation}
	if in.Request.Operation == "draft" || in.Request.Operation == "compose" {
		names = []string{"write", "format", "review"}
	}
	var steps []pricedStep
	var upper []Charge
	versions := make(map[int64]oaedit.PriceVersion)
	for _, stage := range names {
		selected := in.Selected
		if len(in.StageModels) > 0 {
			model, ok := in.StageModels[stage]
			if !ok {
				continue
			}
			selected = &model
		}
		if selected == nil || selected.ID <= 0 || selected.Client == nil || !selected.BillingLimits.Configured() {
			return nil, nil, ErrUnavailable
		}
		version, ok := versions[selected.ID]
		if !ok {
			var err error
			version, err = s.models.PriceVersionAt(ctx, selected.ID, now)
			if err != nil {
				return nil, nil, err
			}
			versions[selected.ID] = version
		}
		if version.IsImage() {
			return nil, nil, oaedit.ErrPriceUnavailable
		}
		charge, err := ceilingTextCharge(version, *selected, now, deadline)
		if err != nil {
			return nil, nil, err
		}
		steps = append(steps, pricedStep{name: stage, model: *selected, version: version})
		upper = append(upper, charge)
	}
	if len(steps) == 0 {
		return nil, nil, ErrUnavailable
	}
	return steps, upper, nil
}

func ceilingTextCharge(version oaedit.PriceVersion, model oaedit.SelectedModel, now, deadline time.Time) (Charge, error) {
	limits := model.BillingLimits
	if len(version.Tiers) == 0 {
		result := version.PriceRates
		for _, window := range version.Windows {
			for at := now.Truncate(time.Minute); !at.After(deadline); at = at.Add(time.Minute) {
				if window.Matches(at) {
					result = maxRates(result, window.PriceRates)
					break
				}
			}
		}
		charge := upperCharge(result, limits)
		charge.Markup = model.Markup
		return charge, nil
	}
	var highest *big.Int
	var result Charge
	for _, tier := range version.Tiers {
		if !tier.ActiveDuring(now, deadline) || !tier.Input.Contains(tier.Input.Cap(limits.InputLimit)) ||
			!tier.Output.Contains(tier.Output.Cap(limits.OutputLimit)) || !tier.Pixels.Contains(0) ||
			tier.ServiceTier != "" && !serviceTierReachable(version.ServiceTier, tier.ServiceTier) {
			continue
		}
		charge := upperCharge(tier.PriceRates, oaedit.BillingLimits{InputLimit: tier.Input.Cap(limits.InputLimit), OutputLimit: tier.Output.Cap(limits.OutputLimit)})
		amount, err := rateUsage(charge)
		if err != nil {
			return Charge{}, err
		}
		if highest == nil || amount.Cmp(highest) > 0 {
			highest, result = amount, charge
		}
	}
	if highest == nil {
		return Charge{}, oaedit.ErrPriceUnavailable
	}
	result.Markup = model.Markup
	return result, nil
}

func serviceTierReachable(requested, tier string) bool {
	return requested == "" || requested == tier || tier == "default" && (requested == "fast" || requested == "priority")
}

func maxRates(a, b oaedit.PriceRates) oaedit.PriceRates {
	return oaedit.PriceRates{InputHitCost: maxDecimal(a.InputHitCost, b.InputHitCost),
		InputMissCost: maxDecimal(a.InputMissCost, b.InputMissCost), OutputCost: maxDecimal(a.OutputCost, b.OutputCost)}
}

func maxDecimal(a, b string) string {
	x, _ := oaedit.DecimalUnits(a)
	y, _ := oaedit.DecimalUnits(b)
	if y > x {
		return b
	}
	return a
}

func upperCharge(rates oaedit.PriceRates, limits oaedit.BillingLimits) Charge {
	return Charge{Price: rates, Usage: &oaedit.TokenUsage{InputMiss: limits.InputLimit, Output: limits.OutputLimit, CacheUnknown: true}}
}

func exceedsLimits(usage *oaedit.TokenUsage, limits oaedit.BillingLimits) bool {
	return usage != nil && (usage.InputMiss > limits.InputLimit || usage.InputHit > limits.InputLimit-usage.InputMiss ||
		usage.Output > limits.OutputLimit)
}

func (r *Run) Stream(ctx context.Context, system, user string, emit func(oaedit.ModelDelta) error) error {
	if r.next >= len(r.steps) {
		return ErrState
	}
	return r.StreamStage(ctx, r.steps[r.next].name, system, user, emit)
}

func (r *Run) StreamStage(ctx context.Context, stage, system, user string, emit func(oaedit.ModelDelta) error) error {
	if r.next >= len(r.steps) || r.steps[r.next].name != stage {
		return ErrState
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	step := r.steps[r.next]
	at := time.Now()
	if len(step.version.Tiers) > 0 && step.version.RatedAt != oaedit.RateFinish {
		if _, err := ceilingTextCharge(step.version, step.model, at, at); err != nil {
			return err
		}
	}
	r.next++
	entryID, workspaceID := r.entry.ID, r.entry.WorkspaceID
	clientID := rand.Text()
	stageIndex, err := r.service.repo.Stage(ctx, workspaceID, entryID, Stage{
		Operation: stage, StartedAt: at, PriceVersion: &step.version, ClientRequestID: clientID,
		ModelID: step.model.ID, ModelName: step.model.Name, Markup: step.model.Markup,
		Quote: oaedit.PriceQuote{VersionID: step.version.ID, EffectiveAt: step.version.EffectiveAt, Meter: step.version.Meter},
	})
	if err != nil {
		return err
	}
	limits := step.model.BillingLimits
	result, streamErr := step.model.Client.StreamUsage(ctx, system, user, oaedit.UsageLimits{
		OutputTokens: limits.OutputLimit, OutputField: limits.OutputField, ClientRequestID: clientID, ServiceTier: step.version.ServiceTier,
	}, emit)
	finished := time.Now()
	quote, quoteErr := actualTextQuote(step.version, at, finished, result)
	over := exceedsLimits(result.Usage, limits) || quoteErr != nil && result.Usage != nil
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settlementWriteTimeout)
	defer cancel()
	if err := r.service.repo.savePricedUsage(saveCtx, workspaceID, entryID, stageIndex, result, over, finished, &quote); err != nil {
		return err
	}
	if streamErr != nil {
		return streamErr
	}
	if over {
		return &oaedit.StageError{Stage: stage, Code: "credits_pending"}
	}
	return nil
}

func actualTextQuote(version oaedit.PriceVersion, started, finished time.Time, result oaedit.UsageResult) (oaedit.PriceQuote, error) {
	var in oaedit.PriceRequest
	in.StartedAt, in.FinishedAt, in.ServiceTier = started, finished, result.ServiceTier
	if result.Usage != nil {
		in.InputTokens = result.Usage.InputHit + result.Usage.InputMiss
		if in.InputTokens < 0 {
			return oaedit.PriceQuote{}, ErrAmount
		}
		in.OutputTokens = result.Usage.Output
	}
	return actualUsageQuote(version, in, version.ServiceTier)
}

func actualUsageQuote(version oaedit.PriceVersion, in oaedit.PriceRequest, requestedTier string) (oaedit.PriceQuote, error) {
	if in.ServiceTier != "" || len(version.Tiers) == 0 {
		return version.Quote(in)
	}
	if requestedTier == "default" || requestedTier == "flex" {
		in.ServiceTier = requestedTier
		return version.Quote(in)
	}
	var chosen oaedit.PriceQuote
	var candidates = map[string]struct{}{"default": {}}
	for _, tier := range version.Tiers {
		if serviceTierReachable(requestedTier, tier.ServiceTier) && tier.ServiceTier != "" {
			candidates[tier.ServiceTier] = struct{}{}
		}
	}
	for tier := range candidates {
		in.ServiceTier = tier
		quote, err := version.Quote(in)
		if err != nil || chosen.VersionID != 0 && chosen.PriceRates != quote.PriceRates {
			return oaedit.PriceQuote{}, oaedit.ErrPriceUnavailable
		}
		if chosen.VersionID == 0 || tier == "default" {
			chosen = quote
		}
	}
	return chosen, nil
}

func (r *Run) Finish(ctx context.Context) error {
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settlementWriteTimeout)
	defer cancel()
	return r.service.repo.Finish(saveCtx, r.entry.WorkspaceID, r.entry.ID)
}

func (r *Run) ID() int64 { return r.entry.ID }
