package analytics

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func fetchAds(ctx context.Context, client *wxopen.Client, token, kind, begin, end string) ([]Day, error) {
	base, own := strings.CutPrefix(kind, "publisher_")
	days := map[string]*Day{}
	at := func(date string) *Day {
		if days[date] == nil {
			days[date] = &Day{Date: date, Kind: kind, State: "ok", Groups: map[string][]Item{}}
		}
		return days[date]
	}
	// 分页过程中若同一天、同一类型或单元重复出现，不能保证没有漏行，保留原快照。
	seenStats := map[[3]string]bool{}
	add := func(r wxopen.AdStat, group string, item Item) error {
		key := [3]string{r.Date, r.Slot, item.ID}
		if seenStats[key] {
			return errors.New("微信广告分页存在重复记录")
		}
		if _, err := time.Parse(time.DateOnly, r.Date); err != nil || r.Date < begin || r.Date > end || r.Slot == "" || item.ID == "" {
			return errors.New("微信广告日期或类型不符")
		}
		seenStats[key] = true
		if own {
			r.Income = r.OwnIncome
		}
		item.Values = adValues(r)
		if len(item.Values) == 0 {
			return errors.New("微信广告记录缺少全部统计指标")
		}
		d := at(r.Date)
		d.Groups[group] = append(d.Groups[group], item)
		return nil
	}
	switch base {
	case "ads":
		stats := client.AdStats
		if own {
			stats = client.PublisherStats
		}
		rows, err := stats(ctx, token, begin, end)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			if err := add(r, "slots", Item{ID: r.Slot, Name: slotName(r.Slot)}); err != nil {
				return nil, err
			}
		}
		for _, d := range days {
			d.Values = slotTotals(d.Groups["slots"])
		}
	case "units":
		units := client.AdUnitStats
		if own {
			units = client.PublisherUnits
		}
		rows, err := units(ctx, token, begin, end)
		if err != nil {
			return nil, err
		}
		for _, unit := range rows {
			for _, r := range unit.Stats {
				item := Item{ID: unit.ID, Name: unit.Name, Labels: map[string]string{"slot": r.Slot}}
				if err := add(r, "units", item); err != nil {
					return nil, err
				}
			}
		}
	case "inventory":
		rows, err := client.PublisherInventory(ctx, token)
		if err != nil {
			return nil, err
		}
		d := at(end)
		for _, r := range rows {
			if r.ID == "" {
				return nil, errors.New("微信未返回广告单元编号")
			}
			var sizes []string
			for _, sz := range r.Sizes {
				sizes = append(sizes, strconv.Itoa(sz.Width)+" × "+strconv.Itoa(sz.Height))
			}
			item := Item{ID: r.ID, Name: r.Name, Labels: map[string]string{"slot": r.Slot, "slot_name": slotName(r.Slot), "size": strings.Join(sizes, "、"), "status": r.Status, "type": r.Type}, Values: presentStats(map[string]*float64{"duration_min": r.Min, "duration_max": r.Max})}
			d.Groups[base] = append(d.Groups[base], item)
		}
	case "settlements":
		settlements := client.Settlements
		if own {
			settlements = client.PublisherSettlements
		}
		bills, totals, err := settlements(ctx, token, begin, end)
		if err != nil {
			return nil, err
		}
		values := presentStats(map[string]*float64{"revenue": totals.Revenue, "penalty": totals.Penalty, "settled": totals.Settled})
		if len(values) > 0 {
			at(end).Values = values
		}
		// 微信返回与窗口相交的完整半月账期。以账期首日落库，相邻窗口覆盖同一条快照。
		seen := map[string]int{}
		for _, bill := range bills {
			item, err := settlementItem(bill)
			if err != nil {
				return nil, err
			}
			if item.Labels["begin"] > end || item.Labels["end"] < begin {
				continue
			}
			d := at(item.Labels["begin"])
			items := d.Groups[base]
			if i, ok := seen[item.ID]; ok {
				if bill.Date > items[i].Labels["updated_at"] {
					items[i] = item
				}
				continue
			}
			seen[item.ID] = len(items)
			d.Groups[base] = append(items, item)
		}
	}

	var out []Day
	for _, date := range slices.Sorted(maps.Keys(days)) {
		out = append(out, *days[date])
	}
	return out, nil
}

func adValues(r wxopen.AdStat) map[string]float64 {
	v := presentStats(map[string]*float64{"exposure": r.Exposure, "requests": r.Requests, "clicks": r.Clicks, "ecpm": r.ECPM})
	if r.Income != nil {
		v["income"] = float64(*r.Income)
	}
	return v
}

// 逐日合计只采纳所有广告位都返回的指标。微信千次曝光收益按曝光量加权。
func slotTotals(items []Item) map[string]float64 {
	totals := map[string]float64{}
	for _, key := range []string{"income", "exposure", "requests", "clicks"} {
		var sum int64
		for i, item := range items {
			v, ok := item.Values[key]
			if !ok {
				break
			}
			sum += int64(v)
			if i == len(items)-1 {
				totals[key] = float64(sum)
			}
		}
	}
	if totals["exposure"] > 0 {
		var weighted bucket
		for _, item := range items {
			n := item.Values["exposure"]
			ecpm, ok := item.Values["ecpm"]
			if n > 0 && !ok {
				return totals
			}
			weighted.add(ecpm, n)
		}
		put(totals, "ecpm", weighted.average())
	}
	return totals
}

func settlementItem(b wxopen.Settlement) (Item, error) {
	if strings.TrimSpace(b.Number) == "" {
		return Item{}, errors.New("微信结算单缺少编号")
	}
	start, err := time.Parse("200601", b.Month)
	if err != nil || b.Order != 1 && b.Order != 2 {
		return Item{}, errors.New("微信结算账期无效")
	}
	stop := start.AddDate(0, 0, 14)
	if b.Order == 2 {
		stop = start.AddDate(0, 1, -1)
		start = start.AddDate(0, 0, 15)
	}
	status := "未知"
	switch b.Status {
	case 1:
		status = "结算中"
	case 2, 3:
		status = "已结算"
	case 4:
		status = "付款中"
	case 5:
		status = "已付款"
	}
	v := map[string]float64{}
	put(v, "amount", b.Amount)
	for _, row := range b.Slots {
		put(v, "slot_"+row.Slot, row.Amount)
	}
	return Item{ID: b.Month + "_" + strconv.Itoa(b.Order) + "_" + b.Number, Name: b.Number, Values: v,
		Labels: map[string]string{"begin": start.Format(time.DateOnly), "end": stop.Format(time.DateOnly), "status": status, "updated_at": b.Date}}, nil
}

func slotName(id string) string {
	switch id {
	case "SLOT_ID_WEAPP_BANNER":
		return "横幅广告"
	case "SLOT_ID_WEAPP_REWARD_VIDEO":
		return "激励视频"
	case "SLOT_ID_WEAPP_INTERSTITIAL":
		return "插屏广告"
	case "SLOT_ID_WEAPP_VIDEO_FEEDS":
		return "视频广告"
	case "SLOT_ID_WEAPP_VIDEO_BEGIN":
		return "视频贴片广告"
	case "SLOT_ID_WEAPP_COVER":
		return "封面广告"
	case "SLOT_ID_WEAPP_BOX":
		return "格子广告"
	case "SLOT_ID_WEAPP_WEPAY_BOTTOM":
		return "支付订单详情页广告"
	case "SLOT_ID_WEAPP_TEMPLATE":
		return "模板广告"
	}
	return id
}
