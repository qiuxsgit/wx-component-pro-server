package aicredit

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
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
	service    *Service
	entry      Entry
	enabled    bool
	steps      []pricedStep
	next       int
	OnEstimate func(oaedit.CreditProgress) error
}

type pricedStep struct {
	name    string
	model   oaedit.SelectedModel
	version oaedit.PriceVersion
}

func (s *Service) Prepare(ctx context.Context, in RunRequest) (*Run, error) {
	config, err := s.repo.Config(ctx)
	if err != nil {
		return nil, err
	}
	if in.Key == "" && !config.Enabled {
		in.Key = rand.Text()
	} else if !runKeyPattern.MatchString(in.Key) {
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
	tracked, err := s.repo.hasUsageRun(ctx, in)
	if err != nil {
		return nil, err
	}
	if tracked {
		return nil, ErrAlreadyStarted
	}
	now := time.Now()
	deadline := now.Add(oaedit.TotalTimeout + 15*time.Second)
	steps, err := s.priceSteps(ctx, in, now, deadline, config.Enabled)
	if err != nil {
		return nil, err
	}
	selected := steps[0].model
	if !config.Enabled {
		return &Run{service: s, steps: steps, entry: Entry{WorkspaceID: in.WorkspaceID, ActorID: in.ActorID, AppID: in.AppID,
			Operation: in.Request.Operation, requestKey: in.Key, DeadlineAt: deadline.Unix()}}, nil
	}
	entry, err := s.repo.Begin(ctx, BeginInput{
		WorkspaceID: in.WorkspaceID, ActorID: in.ActorID, AppID: in.AppID, RequestKey: in.Key,
		Fingerprint: fingerprint, ModelID: selected.ID, ModelName: selected.Name,
		Operation: in.Request.Operation, PointValue: config.PointValue, Markup: selected.Markup,
		RequireBalance: true, Deadline: deadline,
	})
	if err != nil {
		return nil, err
	}
	return &Run{service: s, entry: entry, enabled: true, steps: steps}, nil
}

func (s *Service) priceSteps(ctx context.Context, in RunRequest, now, deadline time.Time, enabled bool) ([]pricedStep, error) {
	names := []string{in.Request.Operation}
	if in.Request.Operation == "chat" && in.Request.Assistant != nil {
		for len(names) < oaedit.MaxChatRounds {
			names = append(names, "chat")
		}
	}
	if in.Request.Operation == "draft" || in.Request.Operation == "compose" {
		names = []string{"write", "format", "review"}
	}
	var steps []pricedStep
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
		if selected == nil || selected.Client == nil || enabled && selected.ID <= 0 {
			return nil, ErrUnavailable
		}
		version, ok := versions[selected.ID]
		if !ok && selected.ID != 0 {
			var err error
			version, err = s.models.PriceVersionAt(ctx, selected.ID, now)
			if err != nil && (enabled || !errors.Is(err, oaedit.ErrPriceUnavailable)) {
				return nil, err
			}
			versions[selected.ID] = version
		}
		if version.IsImage() {
			return nil, oaedit.ErrPriceUnavailable
		}
		steps = append(steps, pricedStep{name: stage, model: *selected, version: version})
		if enabled && !textPriceAvailable(version, now, deadline) {
			return nil, oaedit.ErrPriceUnavailable
		}
	}
	if len(steps) == 0 {
		return nil, ErrUnavailable
	}
	return steps, nil
}

func textPriceAvailable(version oaedit.PriceVersion, from, until time.Time) bool {
	if len(version.Tiers) == 0 {
		return true
	}
	for _, tier := range version.Tiers {
		if tier.ActiveDuring(from, until) && tier.Pixels.Contains(0) && serviceTierReachable(version.ServiceTier, tier.ServiceTier) {
			return true
		}
	}
	return false
}

func serviceTierReachable(requested, tier string) bool {
	return tier == "" || requested == "" || requested == tier || tier == "default" && (requested == "fast" || requested == "priority")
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
	if r.enabled && step.version.RatedAt != oaedit.RateFinish && !textPriceAvailable(step.version, at, at) {
		return oaedit.ErrPriceUnavailable
	}
	r.next++
	entryID, workspaceID := r.entry.ID, r.entry.WorkspaceID
	clientID := rand.Text()
	model := step.model.UpstreamModel
	if model == "" {
		model = step.model.Name
	}
	usageID, err := r.service.repo.startUsage(ctx, usageCall{
		workspaceID: workspaceID, actorID: r.entry.ActorID, creditID: entryID, appID: r.entry.AppID,
		runKey: r.entry.requestKey, operation: stage, round: r.next, started: at, deadline: time.Unix(r.entry.DeadlineAt, 0),
		agentID: step.model.AgentID, agentName: step.model.AgentName, providerID: step.model.ProviderID, providerName: step.model.ProviderName,
		model: model, markup: step.model.Markup,
	})
	if err != nil {
		return err
	}
	var stageIndex int
	var options oaedit.UsageOptions
	if r.enabled {
		stageIndex, err = r.service.repo.Stage(ctx, workspaceID, entryID, Stage{
			Operation: stage, StartedAt: at, PriceVersion: &step.version, ClientRequestID: clientID,
			ModelID: step.model.ID, ModelName: step.model.Name, Markup: step.model.Markup,
			Quote: oaedit.PriceQuote{VersionID: step.version.ID, EffectiveAt: step.version.EffectiveAt, Meter: step.version.Meter},
		})
		if err != nil {
			return err
		}
		options = oaedit.UsageOptions{IncludeUsage: true, ClientRequestID: clientID, ServiceTier: step.version.ServiceTier}
	}
	var outputBytes, estimatedBytes int64
	var lastEstimate time.Time
	insufficient := &oaedit.StageError{Stage: stage, Code: "credits_insufficient"}
	ctx = oaedit.WithModelAccess(ctx, oaedit.ModelAccess{
		WorkspaceID: workspaceID, UserID: r.entry.ActorID, AppID: r.entry.AppID, RunKey: r.entry.requestKey, Round: r.next,
		Operation: stage, AgentName: step.model.AgentName, ProviderName: step.model.ProviderName, Model: model,
	}, r.service.models.SaveModelAccess)
	result, streamErr := step.model.Client.StreamUsage(ctx, system, user, options, func(delta oaedit.ModelDelta) error {
		outputBytes += int64(len(delta.Content) + len(delta.Reasoning))
		now := time.Now()
		// Check large bursts immediately and limit wallet writes for small deltas.
		if r.enabled && outputBytes > estimatedBytes && (now.Sub(lastEstimate) >= 250*time.Millisecond || outputBytes-estimatedBytes >= 4096) {
			lastEstimate, estimatedBytes = now, outputBytes
			receipt, quoteErr := priceTextReceipt(step.version, at, now, oaedit.UsageResult{}, outputBytes)
			if quoteErr == nil {
				points, shortfall, err := r.service.repo.updateTextHold(ctx, workspaceID, entryID, stageIndex, receipt, oaedit.UsageResult{}, false, false)
				if err != nil {
					return err
				}
				if shortfall {
					return insufficient
				}
				if err := r.notifyEstimate(points); err != nil {
					return err
				}
			}
		}
		return emit(delta)
	})
	receipt, quoteErr := priceTextReceipt(step.version, at, time.Now(), result, outputBytes)
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settlementWriteTimeout)
	defer cancel()
	var points int64
	var shortfall bool
	needsReview := quoteErr != nil && receipt.text != nil
	if r.enabled {
		points, shortfall, err = r.service.repo.updateTextHold(saveCtx, workspaceID, entryID, stageIndex, receipt, result, true, needsReview)
	}
	if err := errors.Join(err, r.service.repo.finishUsageRecord(saveCtx, usageID, receipt)); err != nil {
		return err
	}
	if shortfall {
		return insufficient
	}
	if streamErr != nil {
		return streamErr
	}
	if r.enabled && needsReview {
		return &oaedit.StageError{Stage: stage, Code: "credits_pending"}
	}
	if r.enabled && receipt.text != nil {
		return r.notifyEstimate(points)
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

func priceTextReceipt(version oaedit.PriceVersion, started, finished time.Time, result oaedit.UsageResult, outputBytes int64) (usageReceipt, error) {
	receipt := usageReceipt{finished: finished, requestID: result.RequestID, source: "unknown"}
	var err error
	switch {
	case result.Usage != nil:
		receipt.source, receipt.text = "official", result.Usage
		receipt.quote, err = actualTextQuote(version, started, finished, result)
	case outputBytes > 0:
		receipt.source = "estimated"
		receipt.text = &oaedit.TokenUsage{Output: (outputBytes + 3) / 4}
		receipt.quote, err = version.EstimateTextOutput(oaedit.PriceRequest{
			StartedAt: started, FinishedAt: finished, ServiceTier: result.ServiceTier, OutputTokens: receipt.text.Output,
		})
	}
	return receipt, err
}

func (r *Run) notifyEstimate(points int64) error {
	if r.OnEstimate == nil {
		return nil
	}
	value := strconv.FormatInt(points, 10)
	return r.OnEstimate(oaedit.CreditProgress{Enabled: true, Points: &value, Status: "estimated"})
}

func (r *Run) InitialProgress() oaedit.CreditProgress {
	if !r.enabled {
		return oaedit.CreditProgress{Status: "disabled"}
	}
	return oaedit.CreditProgress{Enabled: true, Status: "estimating"}
}

func (r *Run) CreditResult(ctx context.Context) (oaedit.CreditProgress, error) {
	if !r.enabled {
		return r.InitialProgress(), nil
	}
	progress := oaedit.CreditProgress{Enabled: true, Status: "failed"}
	entry, err := r.service.repo.Entry(ctx, r.entry.WorkspaceID, r.entry.ID)
	if err != nil {
		return progress, err
	}
	switch entry.State {
	case Pending:
		progress.Status = "pending_review"
	case Settled, Released:
		value := strconv.FormatInt(entry.Points, 10)
		progress.Status, progress.Points = "settled", &value
	}
	return progress, nil
}

func (r *Run) Finish(ctx context.Context) error {
	if !r.enabled {
		return nil
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settlementWriteTimeout)
	defer cancel()
	return r.service.repo.Finish(saveCtx, r.entry.WorkspaceID, r.entry.ID)
}

func (r *Run) ID() int64 { return r.entry.ID }
