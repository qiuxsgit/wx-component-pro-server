package oaedit

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"
	"unicode/utf8"
)

// AgentProbe holds one immutable request snapshot. Only the public price and
// target metadata go to the approving administrator.
type AgentProbe struct {
	Agent    string
	Version  int64
	Provider string
	Model    string
	Rate     PriceRates
	PriceID  int64
	Revision string
	client   *Client
	prompt   string
	tier     string
}

func (r *AgentRepository) PrepareProbe(ctx context.Context, id int64) (AgentProbe, error) {
	var p AgentProbe
	tx, err := r.models.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return p, err
	}
	defer tx.Rollback() //nolint:errcheck // Read-only snapshot.
	a, err := scanAgent(tx.QueryRowContext(ctx, agentSelect+" WHERE a.id=?", id))
	if err != nil {
		return p, err
	}
	prompts, err := readAgentPrompts(ctx, tx, a)
	if err != nil {
		return p, err
	}
	provider, err := readProvider(ctx, tx, a.ProviderID)
	if err != nil {
		return p, err
	}
	p.client, err = r.models.providerModel(provider, a.Model)
	if err != nil {
		return p, err
	}
	billing, err := readAgentBilling(ctx, tx, a.ProviderID, a.Model)
	if err != nil {
		return p, err
	}
	now := time.Now()
	price, err := readPriceVersion(ctx, tx, billing.ID, now)
	if err != nil {
		return p, err
	}
	if price.IsImage() {
		return p, ErrPriceUnavailable
	}
	p.prompt = prompts.systemPrompt(a.Role)
	rate, err := price.Quote(PriceRequest{StartedAt: now, ServiceTier: price.ServiceTier, InputTokens: int64(utf8.RuneCountInString(p.prompt)), OutputTokens: 256})
	if err != nil {
		return p, err
	}
	p.Agent, p.Version, p.Model, p.Provider = a.Name, a.Version, a.Model, a.ProviderName
	p.Rate, p.PriceID, p.tier = rate.PriceRates, price.ID, price.ServiceTier
	sum := sha256.Sum256([]byte(p.prompt + "\x00" + p.client.endpoint + "\x00" + provider.key + "\x00" + p.tier))
	p.Revision = hex.EncodeToString(sum[:])
	return p, nil
}

// Run accepts only the administrator's own text. Never persist or return the provider response body.
func (p AgentProbe) Run(ctx context.Context, text string) (int, *TokenUsage, error) {
	ctx, cancel := context.WithTimeout(ctx, stageTimeout)
	defer cancel()
	count := 0
	result, err := p.client.StreamUsage(ctx, p.prompt, text, UsageOptions{IncludeUsage: true, ServiceTier: p.tier, MaxTokens: 256}, func(delta ModelDelta) error {
		count += utf8.RuneCountInString(delta.Content)
		return nil
	})
	if err == nil && count == 0 {
		err = errors.New("测试响应没有正文")
	}
	return count, result.Usage, err
}
