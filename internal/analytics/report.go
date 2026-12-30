package analytics

import (
	"cmp"
	"maps"
	"slices"
	"strings"
)

func percent(current, previous float64) *float64 {
	if previous == 0 {
		return nil
	}
	return ptr((current - previous) * 100 / previous)
}
func ptr(v float64) *float64    { return &v }
func newResult(f Filter) Result { return Result{End: f.End, State: "ok", Items: []Item{}} }
func report(f Filter, route string, accounts []Account) Result {
	r := newResult(f)
	switch {
	case strings.Contains(route, "metrics/") || route == "trend" || route == "ads/trend":
		m := f.Metric
		if strings.Contains(route, "metrics/") {
			_, m, _ = strings.Cut(route, "metrics/")
		}
		r = metric(f, accounts, m)
	case strings.HasSuffix(route, "insights") || strings.HasSuffix(route, "/evidence"):
		r = insights(f, accounts, route)
	case strings.HasPrefix(route, "ads/"):
		r = adsReport(f, route, accounts)
	case strings.HasPrefix(route, "sources/") || route == "follow-sources":
		r = sources(f, route, accounts)
	case route == "accounts":
		for _, a := range accounts {
			m, second := "mp_visit_uv_daily_avg", "mp_visit_pv"
			if a.Type == 1 {
				m, second = "oa_read_daily_avg", "oa_new_user"
			}
			row := accountRow(a)
			secondary := metric(f, []Account{a}, second)
			put(row.Values, second, secondary.Value)
			if f.AllowedAppIDs != nil {
				if a.permits(kindOf(second)) {
					row.Samples = secondary.Samples
				}
				if !a.permits(kindOf(m)) {
					r.Items = append(r.Items, row)
					continue
				}
			}
			primary := metric(f, []Account{a}, m)
			row.State = primary.State
			if primary.State != "blocked" {
				row.Message = primary.Message
			}
			put(row.Values, m, primary.Value)
			if f.AllowedAppIDs != nil {
				maps.Copy(primary.Samples, row.Samples)
				row.Samples = primary.Samples
			}
			compareRow(&row, primary)
			r.Items = append(r.Items, row)
		}
		sortItems(r.Items, "value")
	default:
		r = topics(f, route, accounts)
	}
	if r.Total == 0 {
		r.Total = len(r.Items)
	}
	if len(r.Items) > 0 && f.Limit > 0 {
		start := min(max(f.Page-1, 0)*f.Limit, len(r.Items))
		r.Items = r.Items[start:min(start+f.Limit, len(r.Items))]
	}
	if r.State == "ok" && r.Value == nil && len(r.Items) == 0 && len(r.Points) == 0 && (r.Total == 0 || f.AllowedAppIDs == nil) {
		r.State = "empty"
	}
	return r
}
func sortItems(items []Item, key string) {
	slices.SortStableFunc(items, func(a, b Item) int {
		av, okA := a.Values[key]
		bv, okB := b.Values[key]
		if okA != okB {
			if okA {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(bv, av), cmp.Compare(a.AppID, b.AppID), cmp.Compare(a.ID, b.ID))
	})
}
func accountRow(a Account) Item {
	return Item{ID: a.AppID, AppID: a.AppID, Name: a.Name, Values: map[string]float64{}, Labels: map[string]string{}}
}
func put(values map[string]float64, key string, value *float64) {
	if value != nil {
		values[key] = *value
	}
}
func compareRow(row *Item, r Result) {
	put(row.Values, "value", r.Value)
	put(row.Values, "previous", r.Previous)
	put(row.Values, "change", r.Change)
}

type bucket struct {
	sum, weight float64
	n           int
}

func (b *bucket) add(value, weight float64) {
	if weight > 0 {
		b.sum += value * weight
		b.weight += weight
		b.n++
	}
}
func (b bucket) average() *float64 {
	if b.weight == 0 {
		return nil
	}
	return ptr(b.sum / b.weight)
}
func reading(d Day, m, source string) (float64, float64, bool) {
	if d.confirmedEmpty() && (d.Kind == "mp" || d.Kind == "oa" || d.Kind == "fans" || d.Kind == "sources") {
		return 0, 1, true
	}
	if d.State != "ok" {
		return 0, 0, false
	}
	if m == "source" {
		for _, i := range d.Groups["sources"] {
			if i.ID == source {
				v, ok := i.Values["count"]
				return v, 1, ok
			}
		}
		return 0, 0, false
	}
	value, ok := d.Values[m]
	switch m {
	case "income":
		value /= 100
	case "ctr", "ecpm":
		views, exists := d.Values["exposure"]
		if !exists || views < 0 {
			return 0, 0, false
		}
		if views == 0 {
			return 0, 0, true
		}
		if m == "ctr" {
			clicks, have := d.Values["clicks"]
			return clicks * 100 / views, views, have
		}
		return value / 100, views, ok
	}
	return value, 1, ok
}

func metric(f Filter, accounts []Account, m string) Result {
	kind := kindOf(m)
	if m == "source" {
		kind = "sources"
		if f.Kind == "oa" {
			kind = "oa"
		}
	}
	r := newResult(f)
	r.Total = len(accounts)
	first := f.date(1 - f.Days)
	// Only combine complete current periods. Preserve gaps in the chart when no
	// account has a complete period, without presenting a partial sum as a total.
	byDate := map[string]bucket{}
	partial := map[string]bucket{}
	selected := map[string]map[string]bucket{}
	eligible := 0
	stale := false
	for _, a := range accounts {
		if !a.permits(kind) {
			continue
		}
		eligible++
		accountStale := false
		values := map[string]bucket{}
		n := 0
		for _, d := range a.Days {
			if d.Kind != kind {
				continue
			}
			if kind == "ads" && f.emptyAdDay(d) {
				values[d.Date] = bucket{}
				if d.Date >= first {
					n++
				}
				continue
			}
			v, w, ok := reading(d, m, f.Source)
			if !ok {
				continue
			}
			values[d.Date] = bucket{v * w, w, 1}
			if d.Date >= first {
				n++
			}
			if d.stale() {
				accountStale = true
			}
		}
		target := partial
		if f.AllowedAppIDs != nil && (n == f.Days || r.Covered == 0) {
			if n == f.Days && r.Covered == 0 {
				clear(selected)
			}
			selected[a.AppID] = values
		}
		if n == f.Days {
			stale = stale || accountStale
			target = byDate
			r.Covered++
		}
		for date, x := range values {
			b := target[date]
			b.sum += x.sum
			b.weight += x.weight
			b.n++
			target[date] = b
		}
	}
	count := r.Covered
	if count == 0 {
		byDate = partial
		count = eligible
	}
	weighted := m == "ecpm" || m == "ctr"
	var totals [2]bucket
	dayValue := func(date string, period int) *float64 {
		b, ok := byDate[date]
		if !ok || b.n != count {
			return nil
		}
		t := &totals[period]
		t.n++
		t.sum += b.sum
		if b.weight == 0 {
			return nil
		}
		if weighted {
			t.weight += b.weight
			return b.average()
		}
		t.weight++
		return ptr(b.sum)
	}
	for i := 1 - f.Days; i <= 0; i++ {
		d, prev := f.date(i), f.date(i-f.Days)
		r.Points = append(r.Points, Point{Date: d, PreviousDate: prev, Value: dayValue(d, 0), Previous: dayValue(prev, 1)})
	}
	for i, dest := range []**float64{&r.Value, &r.Previous} {
		b := totals[i]
		if b.n == f.Days && b.weight > 0 {
			if weighted || strings.HasSuffix(m, "_daily_avg") {
				*dest = b.average()
			} else {
				*dest = ptr(b.sum)
			}
		}
	}
	if !stale && r.Value != nil && r.Previous != nil && (kind == "ads" || r.Covered == r.Total) {
		r.Change = percent(*r.Value, *r.Previous)
	}
	switch {
	case eligible == 0 && r.Total > 0:
		r.State = "blocked"
		r.Message = "当前账号暂无此项统计权限，请查看同步状态"
		if r.Total == 1 {
			r.Message = accounts[0].blockedReason(kind)
		}
	case f.publisher && kind == "ads" && totals[0].n == f.Days && totals[0].weight == 0:
		r.State = "empty"
		r.Message = "所选日期暂无广告记录"
	case totals[0].n == 0:
		r.State = "empty"
		r.Message = "暂无完整统计日"
	case stale:
		r.State = "delayed"
		r.Message = "部分日期沿用上次成功数据，暂不比较"
	case f.publisher && kind == "ads" && r.Value != nil && totals[1].n == f.Days && r.Total == r.Covered:
		// 没有对照期广告记录时仅展示本期值。
		r.State = "ok"
	case r.Value == nil || r.Previous == nil || r.Total != r.Covered:
		r.State = "partial"
		r.Message = "部分日期或账号数据不完整"
	}
	if f.AllowedAppIDs != nil {
		r.metricSample(f, m, selected)
	}
	return r
}

func sources(f Filter, route string, accounts []Account) Result {
	r := newResult(f)
	if route == "sources/trend" {
		return metric(f, accounts, "source")
	}
	if route == "sources/accounts" {
		for _, a := range accounts {
			row := accountRow(a)
			v := metric(f, []Account{a}, "source")
			compareRow(&row, v)
			row.Samples = v.Samples
			r.Items = append(r.Items, row)
		}
		sortItems(r.Items, "value")
		return r
	}
	kind, group := "sources", "sources"
	if f.Kind == "oa" {
		kind = "oa"
	}
	if route == "follow-sources" {
		kind, group = "fans", "follow_sources"
	}
	type sourceRow struct {
		Item
		days, prior int
	}
	items := map[string]*sourceRow{}
	first := f.date(1 - f.Days)
	var current, prior, emptyCurrent, emptyPrior int
	var emptyDays [][2]string
	compare := route == "sources/comparison"
	for _, a := range accounts {
		for _, d := range a.Days {
			if d.Kind != kind || !compare && d.Date < first {
				continue
			}
			if d.confirmedEmpty() {
				if f.AllowedAppIDs != nil {
					emptyDays = append(emptyDays, [2]string{a.AppID, d.Date})
				}
				if d.Date >= first {
					emptyCurrent++
				} else {
					emptyPrior++
				}
				continue
			}
			if d.State != "ok" || len(d.Groups[group]) == 0 {
				continue
			}
			if d.Date >= first {
				current++
			} else {
				prior++
			}
			for _, i := range d.Groups[group] {
				count, ok := i.Values["count"]
				if !ok || i.Name == "全部" {
					continue
				}
				row := items[i.ID]
				if row == nil {
					row = &sourceRow{Item: Item{ID: i.ID, Name: i.Name, Values: map[string]float64{}}}
					items[i.ID] = row
				}
				if f.AllowedAppIDs != nil {
					row.observe("count", a.AppID, d.Date, first)
				}
				if d.stale() {
					row.State = "delayed"
				}
				if d.Date >= first {
					row.Values["value"] += count
					row.days++
				} else {
					row.Values["previous"] += count
					row.prior++
				}
			}
		}
	}
	expected := len(accounts) * f.Days
	var total float64
	for _, row := range items {
		if row.days == 0 {
			if emptyCurrent != expected {
				continue
			}
			row.Values["value"] = 0
		}
		val := row.Values
		val["count"] = val["value"]

		if row.State == "delayed" {
			r.State = "delayed"
			r.Message = "部分来源沿用上次成功结果"
		} else if compare && row.days+emptyCurrent == expected && row.prior+emptyPrior == expected {
			if row.prior == 0 {
				val["previous"] = 0
			}
			put(val, "change", percent(val["value"], val["previous"]))
		} else {
			delete(val, "previous")
		}
		if f.AllowedAppIDs != nil {
			for _, x := range emptyDays {
				row.observe("count", x[0], x[1], first)
			}
			if compare {
				row.comparisonReason("count")
			}
		}
		total += val["value"]
		r.Items = append(r.Items, row.Item)
	}
	if r.State != "delayed" && (current+emptyCurrent != expected || compare && prior+emptyPrior != expected) {
		r.State = "partial"
		r.Message = "来源数据待补齐，详情见同步状态"
		if current+emptyCurrent == expected {
			r.Message = "上期来源数据待补齐，详情见同步状态"
		}
	}
	if current+emptyCurrent == expected || total > 0 {
		r.Value = ptr(total)
	}
	if total > 0 {
		for _, i := range r.Items {
			i.Values["share_pct"] = 100 * i.Values["value"] / total
		}
	}
	sortItems(r.Items, "value")
	return r
}

func topics(f Filter, kind string, accounts []Account) Result {
	r := newResult(f)
	first := f.date(1 - f.Days)
	if kind == "portrait" {
		first = f.End
		r.Message = "用户画像按截止日展示"
	}
	for _, a := range accounts {
		groups := map[string]Item{}
		weights := map[string]bucket{}
		engagement := accountRow(a)
		for _, d := range a.Days {
			if d.Date < first || d.State != "ok" {
				continue
			}
			if f.AllowedAppIDs != nil && d.stale() {
				r.State, r.Message = "delayed", "部分日期沿用上次成功数据"
			}
			if kind == "engagement" && d.Kind == "mp" {
				for name, den := range map[string]string{"stay_time_uv": "mp_visit_uv_daily_avg", "stay_time_session": "mp_session_cnt", "visit_depth": "mp_session_cnt"} {
					if value, ok := d.Values[name]; ok {
						b := weights[name]
						b.add(value, d.Values[den])
						if f.AllowedAppIDs != nil && d.Values[den] > 0 {
							engagement.observe(name, a.AppID, d.Date, first)
						}
						weights[name] = b
					}
				}
				continue
			}
			if d.Kind != kind {
				continue
			}
			for _, i := range d.Groups[kind] {
				if kind == "articles" {
					i.AppID = a.AppID
					if f.AllowedAppIDs != nil {
						for k := range i.Values {
							i.observe(k, a.AppID, d.Date, first)
						}
					}
					r.Items = append(r.Items, i)
					continue
				}
				item := groups[i.ID]
				if item.ID == "" {
					item = i
					item.AppID = a.AppID
					item.Values = map[string]float64{}
					item.Labels = maps.Clone(i.Labels)
				}
				for key, v := range i.Values {
					if f.AllowedAppIDs != nil && key != "days" && (key != "stay" || i.Values["pv"] > 0) {
						item.observe(key, a.AppID, d.Date, first)
					}
					switch key {
					case "days":
						item.Values[key] = v
					case "stay":
						b := weights[i.ID]
						b.add(v, i.Values["pv"])
						weights[i.ID] = b
					default:
						item.Values[key] += v
					}
				}
				groups[i.ID] = item
			}
		}
		if kind == "engagement" && len(weights) > 0 {
			item := engagement
			for k, b := range weights {
				put(item.Values, k, b.average())
			}
			r.Items = append(r.Items, item)
		}
		for _, item := range groups {
			if b, ok := weights[item.ID]; ok {
				put(item.Values, "stay", b.average())
			}
			if count, ok := item.Values["count"]; (ok || f.AllowedAppIDs == nil) && item.Values["base"] > 0 {
				item.Values["rate"] = 100 * count / item.Values["base"]
				if f.AllowedAppIDs != nil {
					item.Samples["rate"] = item.Samples["count"]
				}
			}
			r.Items = append(r.Items, item)
		}
	}
	sortItems(r.Items, map[string]string{"pages": "pv", "articles": "read", "portrait": "count", "retention": "base"}[kind])
	return r
}
