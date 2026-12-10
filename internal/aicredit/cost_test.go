package aicredit

import (
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

func TestPointsCombineBeforeRounding(t *testing.T) {
	rates := oaedit.PriceRates{InputHitCost: "0.5", InputMissCost: "2", OutputCost: "8"}
	hit := &oaedit.TokenUsage{InputHit: 8000, InputMiss: 2000, Output: 1000}
	stages := []Charge{{Price: rates, Usage: hit}, {Price: rates, Usage: hit}}
	points, err := Points(stages, "1.5", "0.01")
	// Each call costs 0.016 yuan. The two calls retail at 0.048 yuan in total.
	if err != nil || points != 5 {
		t.Fatalf("got %d points, %v; want 5", points, err)
	}
	if points, err = Points(stages[:1], "1.5", "0.01"); err != nil || points != 3 {
		t.Fatalf("got %d points, %v; want 3", points, err)
	}
}

func TestPointsUseEachInvocationPrice(t *testing.T) {
	use := &oaedit.TokenUsage{InputHit: 10000, Output: 1000}
	stages := []Charge{
		{Price: oaedit.PriceRates{InputHitCost: "0.4", InputMissCost: "8", OutputCost: "2"}, Usage: use},
		{Price: oaedit.PriceRates{InputHitCost: "0.8", InputMissCost: "8", OutputCost: "4"}, Usage: use},
	}
	points, err := Points(stages, "1.25", "0.01")
	if err != nil || points != 3 {
		t.Fatalf("got %d points, %v; want 3", points, err)
	}
}

func TestPointsSkipMissingUsage(t *testing.T) {
	rates := oaedit.PriceRates{InputHitCost: "0.5", InputMissCost: "2", OutputCost: "8"}
	stages := []Charge{{Price: rates, Usage: &oaedit.TokenUsage{InputMiss: 6000, Output: 1000}}, {Price: rates}}
	if points, err := Points(stages, "1.5", "0.01"); err != nil || points != 3 {
		t.Fatalf("confirmed usage with a missing stage: %d points, %v; want 3", points, err)
	}
	if points, err := Points(stages[1:], "1.5", "0.01"); err != nil || points != 0 {
		t.Fatalf("only missing usage: %d points, %v; want 0", points, err)
	}
}

func TestPointsRejectOverflow(t *testing.T) {
	rates := oaedit.PriceRates{InputHitCost: "0.5", InputMissCost: "2", OutputCost: "9999999999.99999999"}
	stages := []Charge{{Price: rates, Usage: &oaedit.TokenUsage{Output: 1000000000}}}
	if _, err := Points(stages, "9999999999", "0.00000001"); err == nil {
		t.Fatal("integer point overflow must be rejected")
	}
}

func TestPointsUseHigherInputRateWithoutCacheBreakdown(t *testing.T) {
	rates := oaedit.PriceRates{InputHitCost: "6", InputMissCost: "2", OutputCost: "8"}
	totalOnly := &oaedit.TokenUsage{InputMiss: 10_000, CacheUnknown: true}
	points, err := Points([]Charge{{Price: rates, Usage: totalOnly}}, "1", "0.01")
	if err != nil || points != 6 {
		t.Fatalf("unknown cache class: %d points, %v", points, err)
	}
}
