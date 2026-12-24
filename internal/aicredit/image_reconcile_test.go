package aicredit

import (
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

func TestReconcilePendingImage(t *testing.T) {
	for _, tc := range []struct {
		name   string
		meter  oaedit.PriceMeter
		usage  StageUsage
		charge int64
		reject bool
	}{
		{"release", oaedit.ImageCount, StageUsage{Release: true}, 0, false},
		{"charge one", oaedit.ImageCount, StageUsage{ImageUsage: &oaedit.ImageUsage{OutputImages: 1}}, 20, false},
		{"token capped at hold", oaedit.ImageToken, StageUsage{ImageUsage: &oaedit.ImageUsage{OutputImages: 1, ImageOutput: 5000}}, 30, false},
		{"missing tokens", oaedit.ImageToken, StageUsage{ImageUsage: &oaedit.ImageUsage{OutputImages: 1}}, 0, true},
		{"two images", oaedit.ImageCount, StageUsage{ImageUsage: &oaedit.ImageUsage{OutputImages: 2}}, 0, true},
		{"missing image", oaedit.ImageCount, StageUsage{}, 0, true},
		{"wrong stage", oaedit.ImageCount, StageUsage{Index: 1, Release: true}, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			price := oaedit.PriceVersion{ID: 1, PriceInput: oaedit.PriceInput{
				Enabled: true, Meter: tc.meter, EffectiveAt: now.Add(-time.Minute),
				PriceRates: oaedit.PriceRates{OutputImageCost: "0.2", ImageOutputCost: "100"},
			}}
			e := Entry{State: Pending, Held: 30, Markup: "1", PointValue: "0.01", Stages: []Stage{{
				StartedAt: now, PriceVersion: &price, ImageSpec: &oaedit.ImageSpec{Width: 1024, Height: 1024}, NeedsReview: true,
			}}}
			b := Balance{Frozen: 30}
			apply := func() error { return reconcileEntry(&e, &b, 7, "已核实", []StageUsage{tc.usage}) }
			err := apply()
			if tc.reject {
				if err == nil || b.Frozen != 30 {
					t.Fatalf("accepted invalid reconciliation %+v", e)
				}
				return
			}
			want := Settled
			if tc.charge == 0 {
				want = Released
			}
			if err != nil || b != (Balance{Available: 30 - tc.charge, Charged: tc.charge}) || e.State != want ||
				e.ReconciledBy != 7 || e.Reason != "已核实" || e.Stages[0].NeedsReview {
				t.Fatalf("entry %+v wallet %+v err %v", e, b, err)
			}
			if err := apply(); err != ErrState || b.Frozen != 0 {
				t.Fatalf("duplicate: %v %+v", err, b)
			}
		})
	}
}

func TestReleaseNeedsPendingImage(t *testing.T) {
	for _, state := range []State{Running, Pending, Released, Settled} {
		e := Entry{State: state, Stages: []Stage{{NeedsReview: true}}}
		if err := reconcileEntry(&e, &Balance{}, 7, "核对", []StageUsage{{Release: true}}); err == nil {
			t.Errorf("released text %s", state)
		}
	}
}
