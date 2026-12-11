package oaedit

import (
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	ErrPriceInput       = errors.New("请核对模型、生效时间、计费单价、档位条件和用量上限。单价须为非负数且最多八位小数")
	ErrPriceOverlap     = errors.New("同一条件下的定价时段、用量区间或图片规格不能重叠")
	ErrPriceConflict    = errors.New("同一模型已有该生效时间的定价版本")
	ErrPriceNotFound    = errors.New("定价版本不存在")
	ErrPriceUnavailable = errors.New("模型定价暂未启用")
)

const minutesPerDay = 24 * 60

var beijing = time.FixedZone("CST", 8*60*60)

type PriceRates struct {
	InputMissCost        string `json:"input_miss_cost"`
	InputHitCost         string `json:"input_hit_cost"`
	OutputCost           string `json:"output_cost"`
	FirstImageCost       string `json:"first_image_cost,omitempty"`
	InputImageCost       string `json:"input_image_cost,omitempty"`
	OutputImageCost      string `json:"output_image_cost,omitempty"`
	TextInputCost        string `json:"text_input_cost,omitempty"`
	ImageInputCost       string `json:"image_input_cost,omitempty"`
	CachedTextInputCost  string `json:"cached_text_input_cost,omitempty"`
	CachedImageInputCost string `json:"cached_image_input_cost,omitempty"`
	TextOutputCost       string `json:"text_output_cost,omitempty"`
	ImageOutputCost      string `json:"image_output_cost,omitempty"`
}

type PriceWindow struct {
	PriceRates
	Weekdays uint8  `json:"weekdays"`
	StartMin int    `json:"start_min"`
	EndMin   int    `json:"end_min"`
	Remark   string `json:"remark"`
}

type PriceInput struct {
	PriceRates
	ModelID     int64         `json:"model_id,string"`
	EffectiveAt time.Time     `json:"effective_at"`
	Windows     []PriceWindow `json:"windows"`
	Enabled     bool          `json:"enabled"`
	Remark      string        `json:"remark"`
	Meter       PriceMeter    `json:"meter,omitempty"`
	RatedAt     PriceTiming   `json:"rated_at,omitempty"`
	ServiceTier string        `json:"service_tier,omitempty"`
	Tiers       []PriceTier   `json:"tiers,omitempty"`
	ImageLimits []ImageLimit  `json:"image_limits,omitempty"`
}

type PriceVersion struct {
	PriceInput
	ID           int64 `json:"id,string"`
	IsCurrent    bool  `json:"is_current"`
	ActiveWindow *int  `json:"active_window"`
}

type priceInterval struct{ start, end int }

func (w PriceWindow) intervals() []priceInterval {
	if w.StartMin < w.EndMin {
		return []priceInterval{{w.StartMin, w.EndMin}}
	}
	return []priceInterval{{w.StartMin, minutesPerDay}, {0, w.EndMin}}
}

// Matches uses the weekday of the call itself, including for the part after midnight.
func (w PriceWindow) Matches(at time.Time) bool {
	local := at.In(beijing)
	weekday := (int(local.Weekday()) + 6) % 7
	if w.Weekdays&(1<<weekday) == 0 {
		return false
	}
	minute := local.Hour()*60 + local.Minute()
	for _, interval := range w.intervals() {
		if interval.start <= minute && minute < interval.end {
			return true
		}
	}
	return false
}

func (r PriceRates) valid() bool {
	return validModelDecimal(r.InputMissCost) && validModelDecimal(r.InputHitCost) && validModelDecimal(r.OutputCost)
}

func validatePriceInput(in PriceInput) error {
	if in.ModelID <= 0 || in.EffectiveAt.IsZero() || in.EffectiveAt.Year() < 1 || in.EffectiveAt.Year() > 9999 ||
		utf8.RuneCountInString(in.Remark) > 255 {
		return ErrPriceInput
	}
	if err := in.validateOnline(); err != nil {
		return err
	}
	for i, window := range in.Windows {
		if window.Weekdays < 1 || window.Weekdays > 127 || window.StartMin < 0 || window.StartMin >= minutesPerDay ||
			window.EndMin < 0 || window.EndMin >= minutesPerDay || window.StartMin == window.EndMin ||
			!window.valid() || utf8.RuneCountInString(window.Remark) > 255 {
			return ErrPriceInput
		}
		for _, other := range in.Windows[:i] {
			if window.Weekdays&other.Weekdays != 0 && windowsOverlap(window, other) {
				return ErrPriceOverlap
			}
		}
	}
	return nil
}

func windowsOverlap(left, right PriceWindow) bool {
	for _, a := range left.intervals() {
		for _, b := range right.intervals() {
			if max(a.start, b.start) < min(a.end, b.end) {
				return true
			}
		}
	}
	return false
}

func normalizePriceInput(in PriceInput) PriceInput {
	in.EffectiveAt = in.EffectiveAt.UTC().Truncate(time.Second)
	in.Remark = strings.TrimSpace(in.Remark)
	if in.Windows == nil {
		in.Windows = []PriceWindow{}
	}
	return in
}

// markCurrentPrices receives versions ordered by effective time, newest first.
// A disabled effective version takes precedence over previous versions.
func markCurrentPrices(versions []PriceVersion, at time.Time) {
	matched := make(map[int64]bool)
	for i := range versions {
		version := &versions[i]
		version.IsCurrent = !version.EffectiveAt.After(at) && !matched[version.ModelID]
		version.ActiveWindow = nil
		if !version.IsCurrent {
			continue
		}
		matched[version.ModelID] = true
		if version.Enabled {
			version.ActiveWindow = version.activeWindowAt(at)
		}
	}
}

// DecimalUnits returns units of 10^-8 for the same decimal format persisted in MySQL.
func DecimalUnits(value string) (int64, bool) {
	if !validModelDecimal(value) {
		return 0, false
	}
	whole, fraction, _ := strings.Cut(value, ".")
	units, err := strconv.ParseInt(whole+fraction+strings.Repeat("0", 8-len(fraction)), 10, 64)
	return units, err == nil
}

type PriceQuote struct {
	PriceRates
	VersionID   int64        `json:"version_id,string"`
	EffectiveAt time.Time    `json:"effective_at"`
	Window      *PriceWindow `json:"window,omitempty"`
	Tier        *PriceTier   `json:"tier,omitempty"`
	Meter       PriceMeter   `json:"meter,omitempty"`
}

func (v PriceVersion) activeWindowAt(at time.Time) *int {
	for i, window := range v.Windows {
		if window.Matches(at) {
			return &i
		}
	}
	return nil
}

func (v PriceVersion) quoteAt(at time.Time) (PriceQuote, error) {
	return v.Quote(PriceRequest{StartedAt: at, FinishedAt: at})
}

func (v PriceVersion) legacyQuote(at time.Time) PriceQuote {
	quote := PriceQuote{PriceRates: v.PriceRates, VersionID: v.ID, EffectiveAt: v.EffectiveAt, Meter: v.Meter}
	if i := v.activeWindowAt(at); i != nil {
		window := v.Windows[*i]
		quote.Window = &window
		quote.PriceRates = window.PriceRates
	}
	return quote
}
