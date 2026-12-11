package oaedit

import (
	"testing"
	"time"
)

func TestEstimateTextOutputExcludesShadowedAndUnreachableRates(t *testing.T) {
	started := time.Date(2026, time.December, 11, 4, 0, 0, 0, time.UTC)
	version := PriceVersion{ID: 1, PriceInput: PriceInput{Enabled: true, Meter: TextToken,
		EffectiveAt: started.Add(-time.Hour), ServiceTier: "default", Tiers: []PriceTier{
			{PriceRates: PriceRates{OutputCost: "0.01"}, ServiceTier: "flex"},
			{PriceRates: PriceRates{OutputCost: "1"}, ServiceTier: "default"},
			{PriceRates: PriceRates{OutputCost: "4"}, ServiceTier: "default", Date: "2026-12-11", Input: PriceRange{Max: 50}},
			{PriceRates: PriceRates{OutputCost: "3"}, ServiceTier: "default", Date: "2026-12-11", Input: PriceRange{Min: 50}},
		}}}
	quote, err := version.EstimateTextOutput(PriceRequest{StartedAt: started, OutputTokens: 8})
	if err != nil || quote.OutputCost != "3" {
		t.Fatalf("selected output rate %q, err=%v", quote.OutputCost, err)
	}
}
