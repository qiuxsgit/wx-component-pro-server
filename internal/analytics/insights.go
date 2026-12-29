package analytics

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
)

func insights(f Filter, accounts []Account, route string) Result {
	r := newResult(f)
	evidence := strings.HasSuffix(route, "/evidence")
	adOnly := strings.HasPrefix(route, "ads/")
	for _, a := range accounts {
		// Failed attempts may keep the last confirmed values for display, never for alerts.
		a.Days = slices.DeleteFunc(slices.Clone(a.Days), func(d Day) bool { return d.stale() })
		one := []Account{a}
		af := f
		af.Kind = "mp"
		if a.Type == 1 {
			af.Kind = "oa"
		}
		add := func(rule, name string, res Result, fields []Item, reason string) {
			if evidence && (f.Rule != rule || f.Source != af.Source) {
				return
			}
			if res.Change == nil || math.Abs(*res.Change) < 8 {
				return
			}
			if evidence {
				r = res
				r.Items = fields
				r.Message = reason
				return
			}
			row := accountRow(a)
			row.Kind = af.Kind
			row.Rule = rule
			row.ID = a.AppID + "/" + rule + "/" + af.Source
			row.Labels["metric"] = rule
			if rule == "income" || rule == "traffic_income" {
				row.Labels["metric"] = "income"
			}
			if af.Source != "" {
				row.Labels["source"] = af.Source
			}
			if rule == "income" || rule == "traffic_income" {
				row.Kind = "ads"
			}
			compareRow(&row, res)
			verb := "增长"
			if *res.Change < 0 {
				verb = "下降"
			}
			row.Title = a.Name + " · " + name + verb
			row.Description = fmt.Sprintf("%s较上期%s %.1f%%", name, verb, math.Abs(*res.Change))
			if rule == "traffic_income" {
				row.Title = a.Name + " · 流量增长，收入下降"
				row.Description = fmt.Sprintf("日均访问增长 %.1f%%，收入下降 %.1f%%", fields[len(fields)-1].Values["change"], -*res.Change)
			}
			r.Items = append(r.Items, row)
		}
		if !adOnly && (a.Type == 1 && f.OA || a.Type == 2 && f.MP) {
			metrics := map[string]string{"mp_visit_uv_daily_avg": "日均访问人数", "mp_visit_uv_new": "新增用户"}
			if a.Type == 1 {
				metrics = map[string]string{"oa_read_daily_avg": "日均阅读人数", "oa_share_daily_avg": "日均分享人数", "oa_new_user": "新增关注", "oa_cancel_user": "取消关注"}
			}
			for k, name := range metrics {
				af.Source = ""
				v := metric(af, one, k)
				if v.Previous != nil && *v.Previous >= 100 {
					add(k, name, v, nil, "两期数据完整，上期至少 100，变化幅度达到 8%。")
				}
			}
			for _, src := range sources(af, "sources/comparison", one).Items {
				if src.Values["previous"] < 100 {
					continue
				}
				af.Source = src.ID
				label := "打开次数"
				if a.Type == 1 {
					label = "阅读人次"
				}
				add("source", src.Name+label, metric(af, one, "source"), nil, "按相同来源比较完整两期。上期至少 100，变化幅度达到 8%。")
			}
		}
		if !f.Ads || a.Type != 2 || !a.permits("ads") || evidence && !adOnly {
			continue
		}
		af.Source = ""
		income, views := metric(af, one, "income"), metric(af, one, "exposure")
		if income.Change == nil || views.State == "delayed" || views.Previous == nil || views.Value == nil || *views.Previous < 1000 || *views.Value < 1000 {
			continue
		}
		fields := []Item{}
		field := func(name string, v Result) {
			row := Item{Name: name, Values: map[string]float64{}, Labels: map[string]string{"metric": map[string]string{"广告分账收入": "income", "千次曝光收益": "ecpm", "日均访问人数": "mp_visit_uv_daily_avg", "曝光量": "exposure"}[name]}}
			compareRow(&row, v)
			fields = append(fields, row)
		}
		incomeName := "广告分账收入"
		if f.publisher {
			incomeName = "自营广告收入"
		}
		field(incomeName, income)
		fields[0].Labels["metric"] = "income"
		field("曝光量", views)
		ecpm := metric(af, one, "ecpm")
		field("千次曝光收益", ecpm)
		rule := "income"
		if f.MP && a.permits("mp") {
			uv := metric(af, one, "mp_visit_uv_daily_avg")
			if uv.Change != nil {
				field("日均访问人数", uv)
				if *uv.Change > 0 && *income.Change < 0 {
					rule = "traffic_income"
				}
			}
		}
		add(rule, incomeName, income, fields, "两期曝光均至少 1,000 次，分账收入变化达到 8%。")
		if !evidence && math.Abs(*income.Change) >= 8 && rule == "income" {
			i := &r.Items[len(r.Items)-1]
			if ecpm.Change != nil && math.Abs(*ecpm.Change) > 12 {
				i.Description += fmt.Sprintf("，千次收益 %+.1f%%", *ecpm.Change)
			} else if views.Change != nil {
				i.Description += fmt.Sprintf("，曝光量 %+.1f%%", *views.Change)
			}
		}
	}
	if evidence {
		if r.Value == nil {
			r.State = "empty"
			r.Message = "统计数据已更新，请刷新洞察"
		}
		return r
	}
	slices.SortFunc(r.Items, func(a, b Item) int {
		return cmp.Or(cmp.Compare(math.Abs(b.Values["change"]), math.Abs(a.Values["change"])), cmp.Compare(a.ID, b.ID))
	})
	if f.Limit == 3 {
		seen := map[string]bool{}
		var primary, more []Item
		for _, row := range r.Items {
			if seen[row.AppID] {
				more = append(more, row)
			} else {
				primary = append(primary, row)
				seen[row.AppID] = true
			}
		}
		r.Items = append(primary, more...)
	}
	return r
}
