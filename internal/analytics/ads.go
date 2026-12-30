package analytics

import (
	"cmp"
	"slices"
	"strings"
)

type adTotals struct {
	income, views, clicks, requests, weighted float64
	missing                                   map[string]bool
	days                                      int
}

func (a *adTotals) add(v map[string]float64) {
	for _, k := range []string{"income", "exposure", "clicks", "requests", "ecpm"} {
		if _, ok := v[k]; !ok {
			if views, present := v["exposure"]; present && views == 0 && (k == "ecpm" || k == "clicks") {
				continue
			}
			if a.missing == nil {
				a.missing = map[string]bool{}
			}
			a.missing[k] = true
		}
	}
	a.income += v["income"] / 100
	a.views += v["exposure"]
	a.clicks += v["clicks"]
	a.requests += v["requests"]
	a.weighted += v["ecpm"] * v["exposure"] / 100
	a.days++
}
func (a adTotals) values() map[string]float64 {
	if a.days == 0 {
		return map[string]float64{}
	}
	v := map[string]float64{"income": a.income, "exposure": a.views, "clicks": a.clicks, "requests": a.requests}
	for k := range a.missing {
		delete(v, k)
	}
	if a.views > 0 && !a.missing["exposure"] && !a.missing["ecpm"] {
		v["ecpm"] = a.weighted / a.views
	}
	if a.views > 0 && !a.missing["clicks"] && !a.missing["exposure"] {
		v["ctr"] = a.clicks * 100 / a.views
	}
	if a.requests > 0 && !a.missing["requests"] && !a.missing["exposure"] {
		v["exposure_rate"] = a.views * 100 / a.requests
	}
	return v
}
func (f Filter) emptyAdDay(d Day) bool {
	return f.publisher && d.State == "empty" && (f.AllowedAppIDs == nil || d.confirmedEmpty())
}

func (f Filter) matchesSlot(route string, item Item) bool {
	if f.Slot == "" {
		return true
	}
	if f.AllowedAppIDs == nil {
		return item.ID == f.Slot || item.Labels["slot"] == f.Slot
	}
	if route == "ads/units" {
		return item.Labels["slot"] == f.Slot
	}
	return item.ID == f.Slot
}

func adsReport(f Filter, route string, accounts []Account) Result {
	if strings.HasPrefix(route, "ads/settlement") {
		return settlements(f, route, accounts)
	}
	r := newResult(f)
	if route == "ads/inventory" {
		for _, a := range accounts {
			for _, d := range a.Days {
				if d.Kind != "inventory" || d.State != "ok" || d.Date != f.End {
					continue
				}
				for _, item := range d.Groups["inventory"] {
					item.AppID = a.AppID
					item.Labels["account"] = a.Name
					r.Items = append(r.Items, item)
				}
			}
		}
		sortItems(r.Items, "")
		return r
	}
	first := f.date(1 - f.Days)
	if route == "ads/daily" {
		for _, a := range accounts {
			for _, d := range a.Days {
				if d.Kind != "ads" || d.Date < first || d.State != "ok" {
					continue
				}
				item := accountRow(a)
				item.ID = a.AppID + "/" + d.Date
				item.Labels["date"] = d.Date
				var totals adTotals
				totals.add(d.Values)
				item.Values = totals.values()
				if d.stale() {
					r.State = "delayed"
					r.Message = "部分日期沿用上次成功数据"
				}
				r.Items = append(r.Items, item)
			}
		}
		slices.SortFunc(r.Items, func(a, b Item) int {
			return cmp.Or(cmp.Compare(b.Labels["date"], a.Labels["date"]), cmp.Compare(a.AppID, b.AppID))
		})
		return r
	}
	type entry struct {
		row       Item
		now, prev adTotals
	}
	entries := map[string]*entry{}
	var total float64
	totalKnown := true
	excluded := 0
	for _, a := range accounts {
		if route == "ads/contributions" {
			// 和收入卡使用同一批本期收入完整的账号，先排除再按广告位汇总。
			days, empty := 0, 0
			for _, d := range a.Days {
				if d.Kind == "ads" && d.Date >= first {
					if f.emptyAdDay(d) {
						empty++
					}
					if _, _, ok := reading(d, "income", ""); ok {
						days++
					}
				}
			}
			if empty == f.Days {
				continue
			}
			if !a.permits("ads") || days+empty != f.Days {
				excluded++
				if f.Group != "slot" && (f.AllowedAppIDs == nil || f.Slot == "") {
					row := accountRow(a)
					row.State, row.Message = "partial", "本期收入不完整，未计入贡献"
					r.Items = append(r.Items, row)
				}
				continue
			}
		}
		for _, d := range a.Days {
			if d.State != "ok" {
				continue
			}
			var items []Item
			switch {
			case route == "ads/units" && d.Kind == "units":
				items = d.Groups["units"]
			case route == "ads/units" || d.Kind != "ads":
				continue
			case f.Group == "slot" || f.Slot != "":
				items = d.Groups["slots"]
			default:
				items = []Item{{ID: a.AppID, Name: a.Name, Values: d.Values}}
			}
			for _, item := range items {
				if !f.matchesSlot(route, item) {
					continue
				}
				id, app, name := a.AppID, a.AppID, a.Name
				if route == "ads/units" {
					id, name = item.ID, item.Name
				} else if f.Group == "slot" {
					id, name, app = item.ID, item.Name, ""
				}
				key := app + "/" + id
				e := entries[key]
				if e == nil {
					e = &entry{row: Item{ID: id, Name: name, AppID: app, Labels: item.Labels}}
					entries[key] = e
				}
				if d.stale() {
					e.row.State = "delayed"
				}
				if route == "ads/units" {
					e.row.Labels = map[string]string{"account": a.Name, "slot": item.Labels["slot"]}
				}
				if f.AllowedAppIDs != nil && route != "ads/efficiency" {
					for k := range item.Values {
						if d.Date >= first || k == "income" {
							e.row.observe(k, a.AppID, d.Date, first)
						}
					}
				}
				if d.Date >= first {
					e.now.add(item.Values)
					income, known := item.Values["income"]
					totalKnown = totalKnown && known
					total += income / 100
				} else {
					e.prev.add(item.Values)
				}
			}
		}
	}
	for _, e := range entries {
		if e.now.days == 0 {
			continue
		}
		row := e.row
		row.Values = e.now.values()
		if total > 0 && !e.now.missing["income"] && (totalKnown || f.AllowedAppIDs == nil) {
			row.Values["share_pct"] = e.now.income * 100 / total
		}
		expected := f.Days
		if f.Group == "slot" {
			expected *= len(accounts) - excluded
		}

		if row.State == "delayed" {
			r.State = "delayed"
			r.Message = "部分广告统计沿用上次成功结果"
		} else if e.now.days == expected && e.prev.days == expected && !e.prev.missing["income"] && !e.now.missing["income"] {
			row.Values["previous"] = e.prev.income
			put(row.Values, "change", percent(e.now.income, e.prev.income))
		} else if !f.publisher || e.prev.missing["income"] || e.now.missing["income"] {
			r.State = "partial"
			r.Message = "仅汇总微信已返回的广告数据"
		}
		if f.AllowedAppIDs != nil && row.Samples != nil {
			row.comparisonReason("income")
		}
		if route == "ads/efficiency" {
			var uv, pv float64
			var n int
			for _, d := range accounts[0].Days {
				if d.Kind == "mp" && d.Date >= first && d.State == "ok" && !d.stale() {
					if _, ok := d.Values["mp_visit_uv_daily_avg"]; !ok {
						continue
					}
					if _, ok := d.Values["mp_visit_pv"]; !ok {
						continue
					}
					n++
					uv += d.Values["mp_visit_uv_daily_avg"]
					pv += d.Values["mp_visit_pv"]
				}
			}
			row.Values = map[string]float64{}
			if row.State != "delayed" && n == f.Days && e.now.days == f.Days && !e.now.missing["income"] && !e.now.missing["exposure"] {
				if uv > 0 {
					row.Values["arpu"] = e.now.income / uv
					row.Values["per_user_exposure"] = e.now.views / uv
				}
				if pv > 0 {
					row.Values["per_thousand_visits"] = e.now.income * 1000 / pv
				}
			}
			if f.AllowedAppIDs != nil && len(row.Values) < 3 && r.State != "delayed" {
				r.State, r.Message = "partial", "访问或收益数据不完整，或访问分母为零"
			}
		}
		r.Items = append(r.Items, row)
	}
	if excluded > 0 {
		r.State = "partial"
		r.Message = "已排除本期收入不完整的账号"
	}
	sortItems(r.Items, "income")
	return r
}

// The settlement API does not document the currency scale. Never expose
// unconfirmed amounts as yuan or mix them with daily publisher_income.
func settlements(f Filter, route string, accounts []Account) Result {
	r := newResult(f)
	if strings.Contains(route, "totals/") {
		return r
	}
	first := f.date(1 - f.Days)
	seen := map[string]bool{}
	for _, a := range accounts {
		for _, d := range a.Days {
			if d.Kind != "settlements" || d.State != "ok" {
				continue
			}
			for _, v := range d.Groups["settlements"] {
				b, e := v.Labels["begin"], v.Labels["end"]
				if b > f.End || e < first || seen[a.AppID+"/"+v.ID] {
					continue
				}
				seen[a.AppID+"/"+v.ID] = true
				if f.ID != "" {
					if f.ID == v.ID {
						for k := range v.Values {
							if strings.HasPrefix(k, "slot_") {
								r.Items = append(r.Items, Item{Name: slotName(strings.TrimPrefix(k, "slot_")), ID: k, Values: map[string]float64{}})
							}
						}
						sortItems(r.Items, "amount")
						return r
					}
					continue
				}
				item := accountRow(a)
				item.ID = v.ID
				item.Labels = map[string]string{"zone": b + " – " + e, "date": v.Labels["updated_at"], "status": v.Labels["status"]}
				r.Items = append(r.Items, item)
			}
		}
	}
	slices.SortFunc(r.Items, func(a, b Item) int {
		return cmp.Or(cmp.Compare(b.Labels["zone"], a.Labels["zone"]), cmp.Compare(a.AppID, b.AppID), cmp.Compare(a.ID, b.ID))
	})
	if len(r.Items) == 0 {
		r.missingTarget = f.ID != ""
		r.State = "empty"
		r.Message = "当前日期范围暂无结算记录"
	}
	return r
}
