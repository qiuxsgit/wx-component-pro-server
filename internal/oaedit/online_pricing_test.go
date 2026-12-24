package oaedit

import (
	"errors"
	"testing"
	"time"
)

func TestImagePriceAllowsObservedButNotRequestedServiceTier(t *testing.T) {
	in := PriceInput{ModelID: 1, EffectiveAt: time.Now(), Enabled: true, Meter: ImageCount, ServiceTier: "fast",
		Tiers: []PriceTier{{ServiceTier: "fast", PriceRates: PriceRates{OutputImageCost: "0.4"}}}}
	if err := validatePriceInput(in); !errors.Is(err, ErrPriceInput) {
		t.Fatalf("image request tier must be rejected: %v", err)
	}
	in.ServiceTier = ""
	if err := validatePriceInput(in); err != nil {
		t.Fatalf("image response tier should remain configurable: %v", err)
	}
}

func TestPriceTierHolidayAndFinishBoundary(t *testing.T) {
	start := time.Date(2026, 12, 10, 18, 59, 59, 0, beijing)
	finish := start.Add(time.Second)
	peak := PriceRates{InputMissCost: "3", InputHitCost: "1", OutputCost: "4"}
	offPeak := PriceRates{InputMissCost: "1", InputHitCost: "0.5", OutputCost: "2"}
	v := PriceVersion{ID: 8, PriceInput: PriceInput{ModelID: 4, EffectiveAt: start.Add(-time.Hour), Enabled: true, Meter: TextToken, RatedAt: RateFinish, Tiers: []PriceTier{
		{PriceRates: peak, Weekdays: 127, StartMin: 480, EndMin: 1140},
		{PriceRates: offPeak},
		{PriceRates: offPeak, Date: "2026-12-10"},
	}}}
	if err := validatePriceInput(v.PriceInput); err != nil {
		t.Fatal(err)
	}
	for _, dates := range [][2]time.Time{{start, finish}, {start, start}} {
		q, err := v.Quote(PriceRequest{StartedAt: dates[0], FinishedAt: dates[1]})
		if err != nil || q.PriceRates != offPeak || q.Tier == nil || q.Tier.Date != "2026-12-10" {
			t.Fatalf("holiday quote = %+v, %v", q, err)
		}
	}
	v.Tiers = v.Tiers[:2]
	q, err := v.Quote(PriceRequest{StartedAt: start, FinishedAt: finish})
	if err != nil || q.PriceRates != offPeak || q.Tier == nil || q.Tier.Weekdays != 0 {
		t.Fatalf("completion boundary = %+v, %v", q, err)
	}
}

func TestPriceTierContextAndOutputRanges(t *testing.T) {
	timePoint := time.Date(2026, 12, 10, 12, 0, 0, 0, beijing)
	v := PriceVersion{ID: 4, PriceInput: PriceInput{ModelID: 7, Enabled: true, EffectiveAt: timePoint, Meter: TextToken, Tiers: []PriceTier{
		{PriceRates: PriceRates{InputMissCost: "1", InputHitCost: "1", OutputCost: "1"}, Input: PriceRange{Max: 32000}},
		{PriceRates: PriceRates{InputMissCost: "2", InputHitCost: "2", OutputCost: "2"}, Input: PriceRange{Min: 32000, Max: 128000}},
		{PriceRates: PriceRates{InputMissCost: "3", InputHitCost: "3", OutputCost: "3"}, Input: PriceRange{Min: 128000}, Output: PriceRange{Max: 1000}},
		{PriceRates: PriceRates{InputMissCost: "4", InputHitCost: "4", OutputCost: "4"}, Input: PriceRange{Min: 128000}, Output: PriceRange{Min: 1000}},
	}}}
	if err := validatePriceInput(v.PriceInput); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		input, output int64
		want          string
	}{{32000, 1000, "1"}, {32001, 1001, "2"}, {128000, 1000, "2"}, {128001, 1000, "3"}, {128001, 1001, "4"}} {
		q, err := v.Quote(PriceRequest{StartedAt: timePoint, InputTokens: tc.input, OutputTokens: tc.output})
		if err != nil || q.OutputCost != tc.want {
			t.Fatalf("%+v quote = %+v, %v", tc, q, err)
		}
	}
	v.Tiers[2].Input.Min = 127999
	if err := validatePriceInput(v.PriceInput); !errors.Is(err, ErrPriceOverlap) {
		t.Fatalf("overlap: %v", err)
	}
}

func TestLegacyPriceVersionRemainsEquivalent(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, beijing)
	v := PriceVersion{ID: 5, PriceInput: PriceInput{Enabled: true, EffectiveAt: now, PriceRates: PriceRates{InputMissCost: "3", InputHitCost: "2", OutputCost: "4"}, Windows: []PriceWindow{
		{PriceRates: PriceRates{InputMissCost: "1", InputHitCost: "0.5", OutputCost: "2"}, Weekdays: 127, StartMin: 720, EndMin: 750},
	}}}
	q, err := v.Quote(PriceRequest{StartedAt: now, FinishedAt: now.Add(time.Hour)})
	if err != nil || q.Window == nil || q.OutputCost != "2" || q.VersionID != v.ID {
		t.Fatalf("legacy quote = %+v, %v", q, err)
	}
}

func TestImageModelPriceCoverage(t *testing.T) {
	start := time.Date(2026, 12, 10, 18, 59, 59, 0, beijing)
	model := SelectedImageModel{Adapter: "openai", Spec: ImageSpec{Width: 2, Height: 3, Quality: "medium"}, Meter: ImageCount}
	evening := PriceTier{Date: "2026-12-10", StartMin: 19 * 60, EndMin: 20 * 60, Pixels: PriceRange{Max: 6}}
	for _, tc := range []struct {
		name   string
		timing PriceTiming
		tiers  []PriceTier
		want   bool
	}{
		{"flat", RateStart, nil, true},
		{"below minimum", RateStart, []PriceTier{{Pixels: PriceRange{Min: 6}}}, false},
		{"above maximum", RateStart, []PriceTier{{Pixels: PriceRange{Max: 5}}}, false},
		{"second tier only", RateStart, []PriceTier{{Pixels: PriceRange{Max: 5}}, {Pixels: PriceRange{Min: 5, Max: 6}, ServiceTier: "fast"}}, true},
		{"no chargeable input", RateStart, []PriceTier{{Input: PriceRange{Min: 1}}}, false},
		{"wrong date", RateStart, []PriceTier{{Date: "2026-12-11"}}, false},
		{"before start", RateStart, []PriceTier{evening}, false},
		{"finish during holiday rate", RateFinish, []PriceTier{evening}, true},
		{"active weekday", RateStart, []PriceTier{{Weekdays: 8, StartMin: 18 * 60, EndMin: 19 * 60}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := PriceVersion{PriceInput: PriceInput{Meter: model.Meter, RatedAt: tc.timing, Tiers: tc.tiers}}
			if got := model.hasImagePrice(v, start); got != tc.want {
				t.Fatalf("price coverage=%v want %v", got, tc.want)
			}
		})
	}
	model.Meter = ImageToken
	model.InputTokens, model.OutputTokens = 20, 50
	v := PriceVersion{PriceInput: PriceInput{Meter: ImageToken, Tiers: []PriceTier{{Input: PriceRange{Max: 10}, Output: PriceRange{Min: 40}}}}}
	if !model.hasImagePrice(v, start) {
		t.Fatal("valid usage band below cap rejected")
	}
	v.Tiers[0].Output.Min = 50
	if model.hasImagePrice(v, start) {
		t.Fatal("accepted output band above maximum chargeable usage")
	}
}
