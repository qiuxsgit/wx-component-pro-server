package oaedit

import (
	"math"
	"slices"
	"time"
)

type PriceMeter string
type PriceTiming string

const (
	TextToken  PriceMeter  = "text_token"
	ImageCount PriceMeter  = "image_count"
	ImageToken PriceMeter  = "image_token"
	RateStart  PriceTiming = "start"
	RateFinish PriceTiming = "finish"
)

type PriceRange struct {
	Min int64 `json:"min,omitempty"`
	Max int64 `json:"max,omitempty"`
}

func (r PriceRange) valid() bool { return r.Min >= 0 && (r.Max == 0 || r.Max > r.Min) }

func (r PriceRange) Contains(n int64) bool {
	return (r.Min == 0 && n == 0 || n > r.Min) && (r.Max == 0 || n <= r.Max)
}

func (r PriceRange) Cap(n int64) int64 {
	if r.Max > 0 {
		return min(n, r.Max)
	}
	return n
}

func (r PriceRange) overlaps(other PriceRange) bool {
	return (r.Max == 0 || r.Max > other.Min) && (other.Max == 0 || other.Max > r.Min)
}

type PriceTier struct {
	PriceRates
	ServiceTier string     `json:"service_tier,omitempty"`
	Date        string     `json:"date,omitempty"`
	Weekdays    uint8      `json:"weekdays,omitempty"`
	StartMin    int        `json:"start_min,omitempty"`
	EndMin      int        `json:"end_min,omitempty"`
	Input       PriceRange `json:"input"`
	Output      PriceRange `json:"output"`
	Pixels      PriceRange `json:"pixels"`
}

type ImageSpec struct {
	Width   int    `json:"width"`
	Height  int    `json:"height"`
	Quality string `json:"quality"`
}

func (s ImageSpec) Valid() bool {
	return s.Width > 0 && s.Width <= 8192 && s.Height > 0 && s.Height <= 8192 && len(s.Quality) <= 24
}

func (s ImageSpec) Pixels() int64 { return int64(s.Width) * int64(s.Height) }

type ImageLimit struct {
	ImageSpec
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
}

type ImageUsage struct {
	InputImages      int64       `json:"input_images"`
	OutputImages     int64       `json:"output_images"`
	TextInput        int64       `json:"text_input"`
	ImageInput       int64       `json:"image_input"`
	CachedTextInput  int64       `json:"cached_text_input"`
	CachedImageInput int64       `json:"cached_image_input"`
	TextOutput       int64       `json:"text_output"`
	ImageOutput      int64       `json:"image_output"`
	OutputSizes      []ImageSpec `json:"output_sizes,omitempty"`
}

type PriceRequest struct {
	StartedAt, FinishedAt             time.Time
	ServiceTier                       string
	InputTokens, OutputTokens, Pixels int64
}

func validServiceTier(tier string) bool {
	return tier == "" || tier == "default" || tier == "fast" || tier == "priority" || tier == "flex"
}

func (r PriceRates) validFor(meter PriceMeter) bool {
	var optional []string
	switch meter {
	case ImageCount:
		if !validModelDecimal(r.OutputImageCost) {
			return false
		}
		optional = []string{r.FirstImageCost, r.InputImageCost}
	case ImageToken:
		if !validModelDecimal(r.TextInputCost) || !validModelDecimal(r.ImageOutputCost) {
			return false
		}
		optional = []string{r.ImageInputCost, r.CachedTextInputCost, r.CachedImageInputCost, r.TextOutputCost}
	default:
		return r.valid()
	}
	return !slices.ContainsFunc(optional, func(value string) bool { return value != "" && !validModelDecimal(value) })
}

func (in PriceInput) validateOnline() error {
	if in.Meter != "" && in.Meter != TextToken && in.Meter != ImageCount && in.Meter != ImageToken ||
		in.RatedAt != "" && in.RatedAt != RateStart && in.RatedAt != RateFinish || !validServiceTier(in.ServiceTier) ||
		in.IsImage() && in.ServiceTier != "" ||
		len(in.Windows) > 0 && (len(in.Tiers) > 0 || in.IsImage()) || len(in.Tiers) == 0 && !in.validFor(in.Meter) {
		return ErrPriceInput
	}
	for i, tier := range in.Tiers {
		if !tier.valid(in.Meter) {
			return ErrPriceInput
		}
		for _, other := range in.Tiers[:i] {
			if tier.overlaps(other) {
				return ErrPriceOverlap
			}
		}
	}
	if !in.IsImage() && len(in.ImageLimits) > 0 || in.Meter == ImageToken && len(in.ImageLimits) == 0 {
		return ErrPriceInput
	}
	for i, limit := range in.ImageLimits {
		if !limit.Valid() || limit.Quality == "auto" || in.Meter == ImageToken && (limit.Quality == "" || limit.InputTokens < 1 || limit.OutputTokens < 1) {
			return ErrPriceInput
		}
		for _, other := range in.ImageLimits[:i] {
			if other.ImageSpec == limit.ImageSpec {
				return ErrPriceOverlap
			}
		}
	}
	return nil
}

func (in PriceInput) IsImage() bool { return in.Meter == ImageCount || in.Meter == ImageToken }

func (t PriceTier) valid(meter PriceMeter) bool {
	if !validServiceTier(t.ServiceTier) || t.Weekdays > 127 || !t.Input.valid() || !t.Output.valid() || !t.Pixels.valid() ||
		!t.validFor(meter) || t.StartMin < 0 || t.StartMin >= minutesPerDay || t.EndMin < 0 || t.EndMin >= minutesPerDay ||
		t.StartMin == t.EndMin && t.StartMin != 0 {
		return false
	}
	if t.Date != "" {
		_, err := time.Parse(time.DateOnly, t.Date)
		return err == nil && t.Weekdays == 0
	}
	return true
}

func (t PriceTier) period() PriceWindow {
	if t.StartMin == 0 && t.EndMin == 0 {
		return PriceWindow{Weekdays: 127, EndMin: minutesPerDay}
	}
	return PriceWindow{Weekdays: 127, StartMin: t.StartMin, EndMin: t.EndMin}
}

func (t PriceTier) rank() int {
	rank := 0
	if t.ServiceTier != "" {
		rank += 3
	}
	if t.Date != "" {
		return rank + 2
	}
	if t.Weekdays != 0 || t.StartMin != 0 || t.EndMin != 0 {
		return rank + 1
	}
	return rank
}

func (t PriceTier) overlaps(other PriceTier) bool {
	if t.ServiceTier != other.ServiceTier || t.Date != other.Date || t.rank() != other.rank() ||
		!t.Input.overlaps(other.Input) || !t.Output.overlaps(other.Output) || !t.Pixels.overlaps(other.Pixels) {
		return false
	}
	if t.Weekdays != 0 && other.Weekdays != 0 && t.Weekdays&other.Weekdays == 0 {
		return false
	}
	return windowsOverlap(t.period(), other.period())
}

func (t PriceTier) active(at time.Time) bool {
	local := at.In(beijing)
	if t.Date != "" && t.Date != local.Format(time.DateOnly) {
		return false
	}
	if t.Weekdays != 0 && t.Weekdays&(1<<((int(local.Weekday())+6)%7)) == 0 {
		return false
	}
	return t.period().Matches(at)
}

func (v PriceVersion) Quote(in PriceRequest) (PriceQuote, error) {
	if !v.Enabled || v.EffectiveAt.After(in.StartedAt) {
		return PriceQuote{}, ErrPriceUnavailable
	}
	at := in.StartedAt
	if v.RatedAt == RateFinish && !in.FinishedAt.IsZero() {
		at = in.FinishedAt
	}
	if len(v.Tiers) == 0 {
		return v.legacyQuote(at), nil
	}
	var match *PriceTier
	for i := range v.Tiers {
		t := &v.Tiers[i]
		if (t.ServiceTier == "" || t.ServiceTier == in.ServiceTier) && t.active(at) && t.Input.Contains(in.InputTokens) &&
			t.Output.Contains(in.OutputTokens) && t.Pixels.Contains(in.Pixels) && (match == nil || t.rank() > match.rank()) {
			match = t
		}
	}
	if match == nil {
		return PriceQuote{}, ErrPriceUnavailable
	}
	return PriceQuote{PriceRates: match.PriceRates, VersionID: v.ID, EffectiveAt: v.EffectiveAt, Tier: match, Meter: v.Meter}, nil
}

// EstimateTextOutput prices only the output when the provider supplied no usage.
// Input ranges are unknown, so prefer the lowest possible output rate.
func (v PriceVersion) EstimateTextOutput(in PriceRequest) (PriceQuote, error) {
	if !v.Enabled || v.IsImage() || v.EffectiveAt.After(in.StartedAt) {
		return PriceQuote{}, ErrPriceUnavailable
	}
	if len(v.Tiers) == 0 {
		return v.Quote(in)
	}
	services := []string{in.ServiceTier}
	if in.ServiceTier == "" && v.ServiceTier != "" {
		services[0] = v.ServiceTier
		if v.ServiceTier == "fast" || v.ServiceTier == "priority" {
			services = append(services, "default")
		}
	}
	// A quote can change at either edge of an input band. Sample each band at
	// its first possible token count, then use ordinary tier precedence.
	inputs := map[int64]bool{0: true}
	for _, tier := range v.Tiers {
		if in.ServiceTier == "" && v.ServiceTier == "" && !slices.Contains(services, tier.ServiceTier) {
			services = append(services, tier.ServiceTier)
		}
		if tier.Input.Min < math.MaxInt64 {
			inputs[tier.Input.Min+1] = true
		}
		if tier.Input.Max > 0 && tier.Input.Max < math.MaxInt64 {
			inputs[tier.Input.Max+1] = true
		}
	}
	var chosen PriceQuote
	var lowest int64
	for _, service := range services {
		in.ServiceTier = service
		for input := range inputs {
			in.InputTokens = input
			quote, err := v.Quote(in)
			if err != nil {
				continue
			}
			units, ok := DecimalUnits(quote.OutputCost)
			if ok && (chosen.VersionID == 0 || units < lowest || units == lowest && quote.Tier.rank() > chosen.Tier.rank()) {
				chosen, lowest = quote, units
			}
		}
	}
	if chosen.VersionID == 0 {
		return PriceQuote{}, ErrPriceUnavailable
	}
	return chosen, nil
}

func (t PriceTier) ActiveDuring(from, until time.Time) bool {
	for at := from.Truncate(time.Minute); !at.After(until); at = at.Add(time.Minute) {
		if t.active(at) {
			return true
		}
	}
	return false
}
