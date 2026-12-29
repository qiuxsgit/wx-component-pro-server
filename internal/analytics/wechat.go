package analytics

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

// WeChatIssue 仅凭已知错误码分类，不透传微信原文或推断未核实的开通状态。
func WeChatIssue(err error) (state, message string) {
	var api *wxopen.APIError
	if errors.As(err, &api) {
		switch api.ErrCode {
		case 1735:
			return "blocked", "未完成服务商代运营签约（微信 1735）"
		case 1807, 2009:
			return "blocked", fmt.Sprintf("微信未识别有效流量主（微信 %d）", api.ErrCode)
		case 2056:
			return "blocked", "服务商尚未开通变现账户（微信 2056）"
		case 48001, 50001, 61003, 61007:
			return "blocked", fmt.Sprintf("微信接口未获授权（微信 %d）", api.ErrCode)
		case 48004:
			return "blocked", "微信已停用此接口（微信 48004）"
		case 61502:
			return "blocked", "小游戏不支持此统计接口（微信 61502）"
		case 61503:
			return "delayed", "微信统计尚未生成（微信 61503）"
		case 61504:
			return "delayed", "微信系统繁忙（微信 61504）"
		case 1737, 45009, 45011:
			return "delayed", fmt.Sprintf("微信接口调用过于频繁（微信 %d）", api.ErrCode)
		case 61004:
			return "error", "服务商出口 IP 未获微信许可（微信 61004）"
		default:
			return "error", fmt.Sprintf("微信统计拉取失败（微信 %d）", api.ErrCode)
		}
	}
	var field *json.UnmarshalTypeError
	if errors.As(err, &field) {
		return "error", "微信统计返回字段类型不匹配"
	}
	var timeout interface{ Timeout() bool }
	if errors.As(err, &timeout) && timeout.Timeout() {
		return "error", "微信统计请求超时"
	}
	return "error", "微信统计请求或响应异常"
}

// FetchWeChat 读取一个统计类别。单日接口不把空列表、错误日期或未返回字段补成零。
func FetchWeChat(ctx context.Context, client *wxopen.Client, token, kind, begin, end string) ([]Day, error) {
	start, e1 := time.Parse(time.DateOnly, begin)
	stop, e2 := time.Parse(time.DateOnly, end)
	today := time.Now().In(zone).Format(time.DateOnly)
	if e1 != nil || e2 != nil || stop.Before(start) || end >= today {
		return nil, ErrInput
	}
	switch kind {
	case "ads", "units", "settlements", "publisher_ads", "publisher_units", "publisher_inventory", "publisher_settlements":
		return fetchAds(ctx, client, token, kind, begin, end)
	case "portrait":
		// 微信画像只支持昨天、最近 7 天或最近 30 天。日快照仅取昨天。
		if stop.AddDate(0, 0, 1).Format(time.DateOnly) != today {
			return nil, nil
		}
	default:
		if begin != end {
			return nil, ErrInput
		}
	}

	date := stop.Format("20060102")
	day := Day{Date: end, Kind: kind, State: "ok"}
	var items []Item
	var ref string
	switch kind {
	case "mp":
		rows, err := client.DailyVisitTrend(ctx, token, date)
		if err != nil || len(rows) == 0 {
			return nil, err
		}
		r := rows[0]
		ref = r.Date
		day.Values = presentStats(map[string]*float64{
			"mp_visit_uv_daily_avg": r.UV, "mp_visit_pv": r.PV, "mp_visit_uv_new": r.New, "mp_session_cnt": r.Sessions,
			"stay_time_uv": r.StayUV, "stay_time_session": r.StaySession, "visit_depth": r.Depth,
		})
	case "sources":
		r, err := client.VisitDistribution(ctx, token, date)
		if err != nil {
			return nil, err
		}
		ref = r.Date
		for _, group := range r.List {
			if group.Index != "access_source_session_cnt" {
				continue
			}
			for _, i := range group.Items {
				if i.Key == nil || *i.Key <= 0 || i.Value == nil {
					continue
				}
				items = append(items, Item{ID: strconv.Itoa(*i.Key), Name: sourceName(*i.Key), Values: map[string]float64{"count": *i.Value}})
			}
		}
	case "pages":
		r, err := client.VisitPages(ctx, token, date)
		if err != nil {
			return nil, err
		}
		ref = r.Date
		for _, p := range r.List {
			values := presentStats(map[string]*float64{"pv": p.PV, "uv": p.UV, "stay": p.Stay, "entry": p.Entry, "exit": p.Exit, "share": p.Share, "share_uv": p.ShareUV})
			if p.Path != "" && len(values) > 0 {
				items = append(items, Item{ID: p.Path, Name: p.Path, Values: values})
			}
		}
	case "retention":
		r, err := client.DailyRetention(ctx, token, date)
		if err != nil {
			return nil, err
		}
		ref = r.Date
		items = append(retainedUsers("new", r.New), retainedUsers("active", r.Active)...)
	case "portrait":
		r, err := client.DailyPortrait(ctx, token, date)
		if err != nil {
			return nil, err
		}
		ref = strings.TrimSuffix(r.Date, "-"+date)
		items = append(portraitCounts("new", r.New), portraitCounts("active", r.Active)...)
	default:
		return nil, ErrInput
	}
	if len(items) == 0 && len(day.Values) == 0 {
		return nil, nil
	}
	if ref != date {
		return nil, errors.New("微信统计日期不符")
	}
	if len(items) > 0 {
		day.Groups = map[string][]Item{kind: items}
	}
	return []Day{day}, nil
}

func presentStats(raw map[string]*float64) map[string]float64 {
	out := map[string]float64{}
	for k, v := range raw {
		put(out, k, v)
	}
	return out
}

func retainedUsers(cohort string, counts []wxopen.VisitCount) []Item {
	var base float64
	for _, i := range counts {
		if i.Key != nil && *i.Key == 0 && i.Value != nil {
			base = *i.Value
			break
		}
	}
	if base <= 0 {
		return nil
	}
	title := "新增用户"
	if cohort == "active" {
		title = "活跃用户"
	}
	var items []Item
	for _, i := range counts {
		if i.Key == nil || *i.Key <= 0 || i.Value == nil {
			continue
		}
		days := *i.Key
		items = append(items, Item{ID: cohort + "_" + strconv.Itoa(days), Name: fmt.Sprintf("%s %d 日留存", title, days),
			Labels: map[string]string{"cohort": cohort}, Values: map[string]float64{"days": float64(days), "base": base, "count": *i.Value}})
	}
	return items
}

func portraitCounts(cohort string, p wxopen.Portrait) []Item {
	var items []Item
	for _, dim := range []string{"province", "city", "genders", "platforms", "devices", "ages"} {
		for _, row := range p[dim] {
			if row.Name == "" || row.Value == nil {
				continue
			}
			id := row.Name
			if row.ID != nil {
				id = strconv.Itoa(*row.ID)
			}
			items = append(items, Item{ID: cohort + "_" + dim + "_" + id, Name: row.Name, Labels: map[string]string{"cohort": cohort, "dimension": dim}, Values: map[string]float64{"count": *row.Value}})
		}
	}
	return items
}

// 微信访问来源分布的 key 与小程序启动场景值不同。
func sourceName(key int) string {
	names := [...]string{
		"", "小程序历史列表", "搜索", "会话", "扫一扫二维码", "公众号主页", "聊天顶部", "系统桌面", "小程序主页", "附近的小程序",
		"其他", "模板消息", "客服消息", "公众号菜单", "APP 分享", "支付完成页", "长按识别二维码", "相册选取二维码", "公众号文章", "钱包",
		"卡包", "小程序内卡券", "其他小程序", "其他小程序返回", "卡券适用门店列表", "搜索框快捷入口", "小程序客服消息", "公众号下发", "系统会话菜单", "任务栏-最近使用",
		"长按小程序菜单圆点", "连 Wi-Fi 成功页", "城市服务", "微信广告", "其他移动应用", "发现入口-我的小程序", "任务栏-我的小程序", "微信圈子", "手机充值", "H5",
		"插件", "大家在用", "发现页", "浮窗", "附近的人", "看一看", "朋友圈", "企业微信", "视频", "收藏",
		"微信红包", "微信游戏中心", "摇一摇", "公众号导购消息", "识物", "小程序订单", "小程序直播", "群工具",
	}
	if key >= len(names) {
		return "来源 " + strconv.Itoa(key)
	}
	return names[key]
}
