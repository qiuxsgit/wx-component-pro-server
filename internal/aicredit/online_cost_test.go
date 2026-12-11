package aicredit

import (
	"errors"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

func TestImageQuoteUsesConfiguredRatingTime(t *testing.T) {
	now := time.Date(2026, 12, 11, 17, 59, 45, 0, time.FixedZone("CST", 8*60*60))
	spec := oaedit.ImageSpec{Width: 1536, Height: 1024}
	for _, meter := range []oaedit.PriceMeter{oaedit.ImageCount, oaedit.ImageToken} {
		t.Run(string(meter), func(t *testing.T) {
			rates := oaedit.PriceRates{OutputImageCost: "0.2", TextInputCost: "50", ImageOutputCost: "100"}
			v := oaedit.PriceVersion{ID: 17, PriceInput: oaedit.PriceInput{ModelID: 3, Enabled: true, EffectiveAt: now.Add(-time.Minute),
				Meter: meter, RatedAt: oaedit.RateStart, Tiers: []oaedit.PriceTier{
					{PriceRates: rates, Date: "2026-12-11", StartMin: 1080, EndMin: 1200},
				}, ImageLimits: []oaedit.ImageLimit{{ImageSpec: spec, InputTokens: 1000, OutputTokens: 1500}}}}
			if points, _, err := reservedImagePoints(v, spec, now, now.Add(time.Minute), "1", "0.01"); !errors.Is(err, oaedit.ErrPriceUnavailable) {
				t.Fatalf("start pricing accepted a future window: %d points, %v", points, err)
			}
			v.RatedAt = oaedit.RateFinish
			if points, _, err := reservedImagePoints(v, spec, now, now.Add(time.Minute), "1", "0.01"); err != nil || points != 20 {
				t.Fatalf("finish pricing failed to reserve reachable window: %d points, %v", points, err)
			}
		})
	}
}

func TestImageSettlementRequiresActualServiceTierForDifferentPrices(t *testing.T) {
	now := time.Now()
	v := oaedit.PriceVersion{ID: 17, PriceInput: oaedit.PriceInput{ModelID: 3, Enabled: true, EffectiveAt: now.Add(-time.Minute),
		Meter: oaedit.ImageCount, ServiceTier: "fast", Tiers: []oaedit.PriceTier{
			{PriceRates: oaedit.PriceRates{OutputImageCost: "0.2"}},
			{PriceRates: oaedit.PriceRates{OutputImageCost: "0.4"}, ServiceTier: "fast"},
		}}}
	spec := oaedit.ImageSpec{Width: 1536, Height: 1024}
	usage := &oaedit.ImageUsage{OutputImages: 1}
	if quote, err := imageUsageQuote(v, spec, now, now, "", usage); !errors.Is(err, oaedit.ErrPriceUnavailable) {
		t.Fatalf("settlement guessed an unreported tier: %+v, %v", quote, err)
	}
	if quote, err := imageUsageQuote(v, spec, now, now, "default", usage); err != nil || quote.OutputImageCost != "0.2" {
		t.Fatalf("reported default tier quote = %+v, %v", quote, err)
	}
}

func TestOnlineUsageUsesActualServiceTier(t *testing.T) {
	now := time.Now()
	v := oaedit.PriceVersion{ID: 5, PriceInput: oaedit.PriceInput{Enabled: true, EffectiveAt: now, Meter: oaedit.TextToken, Tiers: []oaedit.PriceTier{
		{ServiceTier: "default", PriceRates: oaedit.PriceRates{InputMissCost: "1", InputHitCost: "0.1", OutputCost: "5"}},
		{ServiceTier: "fast", PriceRates: oaedit.PriceRates{InputMissCost: "8", InputHitCost: "0.8", OutputCost: "30"}},
	}}}
	result := oaedit.UsageResult{Started: true, ServiceTier: "default", Usage: &oaedit.TokenUsage{InputMiss: 10_000}}
	q, err := actualTextQuote(v, now, now, result)
	if err != nil || q.Tier == nil || q.Tier.ServiceTier != "default" || q.InputMissCost != "1" {
		t.Fatalf("actual tier = %+v, %v", q, err)
	}
	result.ServiceTier = ""
	if _, err := actualTextQuote(v, now, now, result); err == nil {
		t.Fatal("ambiguous tier was charged")
	}
}

func TestInputBandRatesWholeRequest(t *testing.T) {
	q := oaedit.PriceRates{InputMissCost: "2", InputHitCost: "1", OutputCost: "5"}
	points, err := Points([]Charge{
		{Price: q, Usage: &oaedit.TokenUsage{InputMiss: 10_000, InputHit: 30_000, Output: 10_000}, Markup: "1.5"},
		{Price: q, Usage: &oaedit.TokenUsage{InputMiss: 2000}, Markup: "2"},
	}, "1", "0.01")
	if err != nil || points != 16 {
		t.Fatalf("points = %d, %v", points, err)
	}
}

func TestImageChargesByCountOrTokens(t *testing.T) {
	points, err := Points([]Charge{{Meter: oaedit.ImageCount, Price: oaedit.PriceRates{OutputImageCost: "0.20"}, ImageUsage: &oaedit.ImageUsage{OutputImages: 1}}}, "1.5", "0.01")
	if err != nil || points != 30 {
		t.Fatalf("image count charged %d, %v", points, err)
	}
	points, err = Points([]Charge{{Meter: oaedit.ImageToken, Price: oaedit.PriceRates{TextInputCost: "5", ImageOutputCost: "30"}, ImageUsage: &oaedit.ImageUsage{TextInput: 1000, ImageOutput: 1500}}}, "1.5", "0.01")
	if err != nil || points != 8 {
		t.Fatalf("image tokens charged %d, %v", points, err)
	}
}

func TestHoldCoversReachableBandsAndPinsVersion(t *testing.T) {
	now := time.Date(2026, 12, 11, 17, 59, 45, 0, time.FixedZone("CST", 8*60*60))
	v := oaedit.PriceVersion{ID: 17, PriceInput: oaedit.PriceInput{ModelID: 3, Enabled: true, EffectiveAt: now.Add(-time.Minute),
		Meter: oaedit.TextToken, RatedAt: oaedit.RateFinish, ServiceTier: "fast", Tiers: []oaedit.PriceTier{
			{ServiceTier: "fast", Input: oaedit.PriceRange{Max: 20000}, PriceRates: oaedit.PriceRates{InputMissCost: "1", InputHitCost: "1", OutputCost: "1"}},
			{ServiceTier: "default", StartMin: 1080, EndMin: 1200, Input: oaedit.PriceRange{Max: 20000}, PriceRates: oaedit.PriceRates{InputMissCost: "3", InputHitCost: "1", OutputCost: "2"}},
			{ServiceTier: "default", Input: oaedit.PriceRange{Min: 20000}, PriceRates: oaedit.PriceRates{InputMissCost: "1000", InputHitCost: "1000", OutputCost: "1000"}},
		}}}
	model := oaedit.SelectedModel{ID: 3, Markup: "1.5", BillingLimits: oaedit.BillingLimits{InputLimit: 20000, OutputLimit: 1000}}
	charge, err := ceilingTextCharge(v, model, now, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if points, err := Points([]Charge{charge}, "1", "0.01"); err != nil || points != 10 {
		t.Fatalf("reachable upper hold = %d, %v", points, err)
	}
}
