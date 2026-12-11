package oaedit

import "encoding/json"

type TokenUsage struct {
	InputHit     int64  `json:"input_hit"`
	InputMiss    int64  `json:"input_miss"`
	Output       int64  `json:"output"`
	CacheUnknown bool   `json:"cache_unknown,omitempty"`
	Reasoning    *int64 `json:"reasoning_tokens,omitempty"`
}

type UsageLimits struct {
	OutputTokens    int64
	OutputField     string
	ClientRequestID string
	ServiceTier     string
}

type UsageResult struct {
	Started     bool
	RequestID   string
	Usage       *TokenUsage
	ServiceTier string
}

// decodeUsage leaves uncertain amounts unset. Omitting cache details is distinct
// from supplying inconsistent cache counts.
func decodeUsage(raw json.RawMessage) *TokenUsage {
	var report struct {
		Input       *int64 `json:"prompt_tokens"`
		Output      *int64 `json:"completion_tokens"`
		CacheHit    *int64 `json:"prompt_cache_hit_tokens"`
		CacheMiss   *int64 `json:"prompt_cache_miss_tokens"`
		InputDetail struct {
			Cached *int64 `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
		OutputDetail struct {
			Reasoning *int64 `json:"reasoning_tokens"`
		} `json:"completion_tokens_details"`
	}
	if json.Unmarshal(raw, &report) != nil || report.Input == nil || report.Output == nil || *report.Input < 0 || *report.Output < 0 {
		return nil
	}

	input := *report.Input
	var hit int64
	unknown := input > 0 && report.CacheHit == nil && report.CacheMiss == nil && report.InputDetail.Cached == nil
	switch {
	case report.CacheHit != nil || report.CacheMiss != nil:
		if report.CacheHit == nil || report.CacheMiss == nil {
			return nil
		}
		hit = *report.CacheHit
		if hit < 0 || hit > input || *report.CacheMiss != input-hit ||
			report.InputDetail.Cached != nil && *report.InputDetail.Cached != hit {
			return nil
		}
	case report.InputDetail.Cached != nil:
		hit = *report.InputDetail.Cached
		if hit < 0 || hit > input {
			return nil
		}
	}
	reasoning := report.OutputDetail.Reasoning
	if reasoning != nil && (*reasoning < 0 || *reasoning > *report.Output) {
		reasoning = nil
	}
	return &TokenUsage{InputHit: hit, InputMiss: input - hit, Output: *report.Output, CacheUnknown: unknown, Reasoning: reasoning}
}
