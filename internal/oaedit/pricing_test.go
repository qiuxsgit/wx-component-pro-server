package oaedit

import (
	"errors"
	"testing"
	"time"
)

func TestPriceWindowMatchesBeijingTime(t *testing.T) {
	window := PriceWindow{Weekdays: 31, StartMin: 9 * 60, EndMin: 12 * 60}
	overnight := PriceWindow{Weekdays: 32, StartMin: 22 * 60, EndMin: 6 * 60}
	sunday := PriceWindow{Weekdays: 64, StartMin: 22 * 60, EndMin: 6 * 60}
	weekdayNight := PriceWindow{Weekdays: 31, StartMin: 22 * 60, EndMin: 6 * 60}
	for _, tc := range []struct {
		window PriceWindow
		at     time.Time
		want   bool
	}{
		{window, time.Date(2026, 12, 8, 1, 0, 0, 0, time.UTC), true},
		{window, time.Date(2026, 12, 8, 3, 59, 59, 0, time.UTC), true},
		{window, time.Date(2026, 12, 8, 4, 0, 0, 0, time.UTC), false},
		{window, time.Date(2026, 12, 12, 3, 0, 0, 0, time.UTC), false},
		{overnight, time.Date(2026, 12, 11, 21, 0, 0, 0, time.UTC), true},
		{overnight, time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC), true},
		{overnight, time.Date(2026, 12, 12, 21, 0, 0, 0, time.UTC), false},
		{sunday, time.Date(2026, 12, 12, 21, 0, 0, 0, time.UTC), true},
		{sunday, time.Date(2026, 12, 13, 15, 0, 0, 0, time.UTC), true},
		{sunday, time.Date(2026, 12, 13, 21, 0, 0, 0, time.UTC), false},
		{weekdayNight, time.Date(2026, 12, 13, 21, 0, 0, 0, time.UTC), true},
		{weekdayNight, time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC), true},
		{weekdayNight, time.Date(2026, 12, 11, 21, 0, 0, 0, time.UTC), false},
	} {
		if got := tc.window.Matches(tc.at); got != tc.want {
			t.Errorf("Matches(%s) = %t, want %t", tc.at, got, tc.want)
		}
	}
}

func TestPriceInputWindows(t *testing.T) {
	rates := PriceRates{InputMissCost: "2", InputHitCost: "0.12345678", OutputCost: "8"}
	night := PriceWindow{Weekdays: 1, StartMin: 22 * 60, EndMin: 6 * 60, PriceRates: rates}
	next := PriceWindow{Weekdays: 1, StartMin: 6 * 60, EndMin: 8 * 60, PriceRates: rates}
	in := PriceInput{ModelID: 22, EffectiveAt: time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC), PriceRates: rates, Windows: []PriceWindow{night, next}}
	if err := validatePriceInput(in); err != nil {
		t.Fatalf("adjacent windows: %v", err)
	}
	in.Windows[1].StartMin--
	if err := validatePriceInput(in); !errors.Is(err, ErrPriceOverlap) {
		t.Fatalf("overlap: %v", err)
	}
	in.Windows[1].Weekdays = 2
	if err := validatePriceInput(in); err != nil {
		t.Fatalf("different weekday: %v", err)
	}
	in.Windows[1].Weekdays = 0
	if err := validatePriceInput(in); !errors.Is(err, ErrPriceInput) {
		t.Fatalf("empty weekday: %v", err)
	}
	in.Windows = nil
	in.InputMissCost = "0.123456789"
	if err := validatePriceInput(in); !errors.Is(err, ErrPriceInput) {
		t.Fatalf("precision: %v", err)
	}
}

func TestPriceVersionEffectiveSelection(t *testing.T) {
	at := time.Date(2026, 12, 8, 3, 59, 0, 0, time.UTC)
	input := PriceInput{ModelID: 1, EffectiveAt: at.Add(-time.Hour), Enabled: true}
	window := PriceWindow{Weekdays: 31, StartMin: 9 * 60, EndMin: 12 * 60}
	versions := []PriceVersion{
		{ID: 3, PriceInput: PriceInput{ModelID: 1, EffectiveAt: at.Add(time.Minute), Enabled: false}},
		{ID: 2, PriceInput: input},
		{ID: 1, PriceInput: PriceInput{ModelID: 2, EffectiveAt: at, Enabled: true}},
	}
	versions[1].Windows = []PriceWindow{window}
	markCurrentPrices(versions, at)
	if versions[0].IsCurrent || !versions[1].IsCurrent || versions[1].ActiveWindow == nil || *versions[1].ActiveWindow != 0 || !versions[2].IsCurrent {
		t.Fatalf("before switch: %+v", versions)
	}
	markCurrentPrices(versions, at.Add(time.Minute))
	if !versions[0].IsCurrent || versions[0].ActiveWindow != nil || versions[1].IsCurrent || versions[1].ActiveWindow != nil {
		t.Fatalf("disabled version must take effect at its boundary: %+v", versions)
	}
}

func TestPriceQuoteUsesInvocationTime(t *testing.T) {
	weekday := time.Date(2026, 12, 8, 3, 59, 0, 0, time.UTC)
	base := PriceRates{InputMissCost: "2", InputHitCost: "1", OutputCost: "6"}
	busy := PriceRates{InputMissCost: "4", InputHitCost: "2", OutputCost: "8"}
	version := PriceVersion{ID: 72, PriceInput: PriceInput{
		EffectiveAt: weekday.Add(-time.Hour), Enabled: true, PriceRates: base,
		Windows: []PriceWindow{{Weekdays: 31, StartMin: 540, EndMin: 720, PriceRates: busy}},
	}}
	got, err := version.quoteAt(weekday)
	if err != nil || got.VersionID != version.ID || got.Window == nil || got.Window.PriceRates != busy || got.PriceRates != busy {
		t.Fatalf("busy quote: %+v, %v", got, err)
	}
	got, err = version.quoteAt(weekday.Add(time.Minute))
	if err != nil || got.Window != nil || got.PriceRates != base {
		t.Fatalf("default quote: %+v, %v", got, err)
	}
	version.Enabled = false
	if _, err := version.quoteAt(weekday); !errors.Is(err, ErrPriceUnavailable) {
		t.Fatalf("disabled quote: %v", err)
	}
}
