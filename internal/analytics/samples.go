package analytics

import (
	"slices"
	"time"
)

type Sample struct {
	Current  SamplePeriod `json:"current"`
	Previous SamplePeriod `json:"previous,omitzero"`
	Reason   string       `json:"reason,omitempty"`
}

type SamplePeriod struct {
	Accounts    int      `json:"accounts"`
	AccountDays int      `json:"account_days"`
	Begin       string   `json:"begin,omitempty"`
	End         string   `json:"end,omitempty"`
	Dates       []string `json:"dates,omitempty"`
	ids         map[string]bool
}

func (p *SamplePeriod) add(app, date string) {
	if p.ids == nil {
		p.ids = map[string]bool{}
	}
	p.ids[app] = true
	p.Accounts = len(p.ids)
	p.AccountDays++
	if i, ok := slices.BinarySearch(p.Dates, date); !ok {
		p.Dates = slices.Insert(p.Dates, i, date)
	}
}

// 只统计真正组成趋势点的账号和日期，空广告日、零曝光权重不计入样本。
func (r *Result) metricSample(f Filter, metric string, selected map[string]map[string]bucket) {
	sample := Sample{Current: SamplePeriod{Dates: []string{}}, Previous: SamplePeriod{Dates: []string{}}}
	zeroWeight := false
	for app, values := range selected {
		for _, point := range r.Points {
			v := values[point.Date]
			if v.weight == 0 && v.n > 0 {
				zeroWeight = true
			}
			if point.Value != nil && v.weight > 0 {
				sample.Current.add(app, point.Date)
			}
			if point.Previous != nil && values[point.PreviousDate].weight > 0 {
				sample.Previous.add(app, point.PreviousDate)
			}
		}
	}
	switch {
	case r.State == "delayed":
		sample.Reason = "stale"
	case r.Value == nil && zeroWeight && r.Covered > 0:
		sample.Reason = "zero_denominator"
		r.Message = "本期曝光次数为零，无法计算该指标"
	case r.Value == nil || r.Previous == nil:
		sample.Reason = "incomplete"
	case *r.Previous == 0:
		sample.Reason = "previous_zero"
	case sample.Current.AccountDays != len(selected)*f.Days || sample.Previous.AccountDays != len(selected)*f.Days:
		sample.Reason = "incomplete"
		r.Change = nil
	case r.Change == nil:
		sample.Reason = "partial_coverage"
	}
	r.Samples = map[string]Sample{metric: sample}
}

func (i *Item) observe(key, app, date, first string) {
	if i.Samples == nil {
		i.Samples = map[string]Sample{}
	}
	s := i.Samples[key]
	if date < first {
		s.Previous.add(app, date)
	} else {
		s.Current.add(app, date)
	}
	i.Samples[key] = s
}

func (i *Item) comparisonReason(key string) {
	s := i.Samples[key]
	previous, have := i.Values["previous"]
	switch {
	case i.State == "delayed":
		s.Reason = "stale"
	case !have:
		s.Reason = "incomplete"
	case previous == 0:
		s.Reason = "previous_zero"
	}
	i.Samples[key] = s
}

// 连续的样本用起止日表示，只有存在缺口时才逐日列出。
func compactSamples(samples map[string]Sample) {
	for key, sample := range samples {
		for _, p := range []*SamplePeriod{&sample.Current, &sample.Previous} {
			p.ids = nil
			n := len(p.Dates)
			if n == 0 {
				continue
			}
			first, last := p.Dates[0], p.Dates[n-1]
			start, _ := time.Parse(time.DateOnly, first)
			end, _ := time.Parse(time.DateOnly, last)
			if end.Sub(start) == time.Duration(n-1)*24*time.Hour {
				p.Begin, p.End, p.Dates = first, last, nil
			}
		}
		samples[key] = sample
	}
}
