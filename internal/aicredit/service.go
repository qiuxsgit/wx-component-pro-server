package aicredit

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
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
	AgentRole   oaedit.AgentRole
	WorkspaceID int64
	ActorID     int64
	AppID       string
	Key         string
	Request     oaedit.Request
}

type Run struct {
	service *Service
	entry   Entry
	model   *oaedit.Client
	limits  oaedit.BillingLimits
	steps   []string
	calls   []Charge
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
	selected, err := s.models.SelectionForAgent(ctx, in.AgentRole)
	if errors.Is(err, oaedit.ErrModelNotFound) {
		return nil, ErrUnavailable
	}
	if err != nil {
		return nil, err
	}
	if !selected.BillingLimits.Configured() {
		return nil, ErrUnavailable
	}

	now := time.Now()
	deadline := now.Add(oaedit.TotalTimeout + 15*time.Second)
	versions, err := s.models.PricesDuring(ctx, selected.ID, now, deadline)
	if err != nil {
		return nil, err
	}
	steps := []string{in.Request.Operation}
	if in.Request.Operation == "draft" {
		steps = []string{"write", "format", "review"}
	}
	rates := ceilingRates(versions)
	upper := make([]Charge, len(steps))
	for i := range upper {
		upper[i] = upperCharge(rates, selected.BillingLimits)
	}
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
	return &Run{service: s, entry: entry, model: selected.Client, limits: selected.BillingLimits, steps: steps}, nil
}

func ceilingRates(versions []oaedit.PriceVersion) oaedit.PriceRates {
	result := oaedit.PriceRates{InputHitCost: "0", InputMissCost: "0", OutputCost: "0"}
	for _, version := range versions {
		if !version.Enabled {
			continue
		}
		result = maxRates(result, version.PriceRates)
		for _, window := range version.Windows {
			result = maxRates(result, window.PriceRates)
		}
	}
	return result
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

func (r *Run) Stream(ctx context.Context, system, user string, emit func(string) error) error {
	index := len(r.calls)
	if index >= len(r.steps) {
		return ErrState
	}
	stage := r.steps[index]
	if err := ctx.Err(); err != nil {
		return err
	}
	at := time.Now()
	quote, err := r.service.models.PriceAt(ctx, r.entry.ModelID, at)
	if errors.Is(err, oaedit.ErrPriceUnavailable) {
		return &oaedit.StageError{Stage: stage, Code: "price_unavailable"}
	}
	if err != nil {
		return err
	}
	budget, err := Points(append(r.calls, upperCharge(quote.PriceRates, r.limits)), r.entry.Markup, r.entry.PointValue)
	if err != nil {
		return &oaedit.StageError{Stage: stage, Code: "credits_pending"}
	}
	if budget > r.entry.Held {
		return &oaedit.StageError{Stage: stage, Code: "price_changed"}
	}
	entryID, workspaceID := r.entry.ID, r.entry.WorkspaceID
	clientID := rand.Text()
	stageIndex, err := r.service.repo.Stage(ctx, workspaceID, entryID, Stage{
		Operation: stage, StartedAt: at, Quote: quote, ClientRequestID: clientID,
	})
	if err != nil {
		return err
	}
	result, streamErr := r.model.StreamUsage(ctx, system, user, oaedit.UsageLimits{
		OutputTokens: r.limits.OutputLimit, OutputField: r.limits.OutputField, ClientRequestID: clientID,
	}, emit)
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settlementWriteTimeout)
	defer cancel()
	over := exceedsLimits(result.Usage, r.limits)
	if err := r.service.repo.SaveUsage(saveCtx, workspaceID, entryID, stageIndex, result, over); err != nil {
		return err
	}
	if !over {
		r.calls = append(r.calls, Charge{Price: quote.PriceRates, Usage: result.Usage})
	}
	if streamErr != nil {
		return streamErr
	}
	if over {
		return &oaedit.StageError{Stage: stage, Code: "credits_pending"}
	}
	return nil
}

func (r *Run) Finish(ctx context.Context) error {
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settlementWriteTimeout)
	defer cancel()
	return r.service.repo.Finish(saveCtx, r.entry.WorkspaceID, r.entry.ID)
}

func (r *Run) ID() int64 { return r.entry.ID }
