package wxopen

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"
)

type AdStat struct {
	Slot      string   `json:"ad_slot"`
	Date      string   `json:"date"`
	Requests  *float64 `json:"req_succ_count"`
	Exposure  *float64 `json:"exposure_count"`
	Clicks    *float64 `json:"click_count"`
	OwnIncome *int64   `json:"income"`
	Income    *int64   `json:"publisher_income"` // 小程序分账收入（分）
	ECPM      *float64 `json:"ecpm"`             // 微信返回的广告千次曝光收益（分）
}

type AdUnitStat struct {
	ID    string      `json:"ad_unit_id"`
	Name  string      `json:"ad_unit_name"`
	Stats adStatItems `json:"stat_item"`
}

type adStatItems []AdStat

// 官方参数表将 stat_item 列为数组，HTTPS 示例为单个对象。
func (s *adStatItems) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '{' {
		var item AdStat
		if err := json.Unmarshal(data, &item); err != nil {
			return err
		}
		*s = adStatItems{item}
		return nil
	}
	return json.Unmarshal(data, (*[]AdStat)(s))
}

// 结算金额字段保留微信原值，单位待与账单核对。
type SettlementTotals struct {
	Revenue *float64 `json:"revenue_all"`
	Penalty *float64 `json:"penalty_all"`
	Settled *float64 `json:"settled_revenue_all"`
}

type Settlement struct {
	Date   string   `json:"date"`
	Month  string   `json:"month"`
	Order  int      `json:"order"`
	Status int      `json:"sett_status"`
	Amount *float64 `json:"settled_revenue"`
	Number string   `json:"sett_no"`
	Slots  []struct {
		Slot   string   `json:"slot_id"`
		Amount *float64 `json:"slot_settled_revenue"`
	} `json:"slot_revenue"`
}

// PublisherUnit is the read-only inventory of the mini program's own ad units.
type PublisherUnit struct {
	ID     string `json:"ad_unit_id"`
	Name   string `json:"ad_unit_name"`
	Slot   string `json:"ad_slot"`
	Status string `json:"ad_unit_status"`
	Type   string `json:"ad_unit_type"`
	Sizes  []struct {
		Width  int `json:"width"`
		Height int `json:"height"`
	} `json:"ad_unit_size"`
	Min *float64 `json:"video_duration_min"`
	Max *float64 `json:"video_duration_max"`
}

func (c *Client) PublisherInventory(ctx context.Context, token string) ([]PublisherUnit, error) {
	rows, _, err := adPages[PublisherUnit](ctx, c, token, "get_adunit_list", "", "")
	return rows, err
}
func (c *Client) PublisherStats(ctx context.Context, token, begin, end string) ([]AdStat, error) {
	rows, _, err := adPages[AdStat](ctx, c, token, "publisher_adpos_general", begin, end)
	return rows, err
}
func (c *Client) PublisherUnits(ctx context.Context, token, begin, end string) ([]AdUnitStat, error) {
	rows, _, err := adPages[AdUnitStat](ctx, c, token, "publisher_adunit_general", begin, end)
	return rows, err
}
func (c *Client) PublisherSettlements(ctx context.Context, token, begin, end string) ([]Settlement, SettlementTotals, error) {
	return adPages[Settlement](ctx, c, token, "publisher_settlement", begin, end)
}

const settlementAction = "agency_get_settlement"

func (c *Client) AdStats(ctx context.Context, token, begin, end string) ([]AdStat, error) {
	rows, _, err := adPages[AdStat](ctx, c, token, "agency_get_adpos_genenral", begin, end)
	return rows, err
}

func (c *Client) AdUnitStats(ctx context.Context, token, begin, end string) ([]AdUnitStat, error) {
	rows, _, err := adPages[AdUnitStat](ctx, c, token, "agency_get_adunit_general", begin, end)
	return rows, err
}

func (c *Client) Settlements(ctx context.Context, token, begin, end string) ([]Settlement, SettlementTotals, error) {
	return adPages[Settlement](ctx, c, token, settlementAction, begin, end)
}

// 微信每页会重复区间汇总。按日统计只用 list，账号累计金额只取第一页。
func adPages[T any](ctx context.Context, c *Client, token, action, begin, end string) ([]T, SettlementTotals, error) {
	query := url.Values{"action": {action}, "access_token": {token}}
	var rows []T
	var totals SettlementTotals
	var total int
	for page := 1; ; page++ {
		body := map[string]any{"page": page, "page_size": 100, "start_date": begin, "end_date": end}
		var out struct {
			Ret  int `json:"ret"`
			Base struct {
				Ret int `json:"ret"`
			} `json:"base_resp"`
			List      []T  `json:"list"`
			Inventory []T  `json:"ad_unit"`
			Bills     []T  `json:"settlement_list"`
			Total     *int `json:"total_num"`
			SettlementTotals
		}
		var err error
		if strings.HasPrefix(action, "agency_") {
			err = c.PostJSON(ctx, "/wxa/operationams", query, body, &out)
		} else {
			query.Set("page", strconv.Itoa(page))
			query.Set("page_size", "90")
			if action != "get_adunit_list" {
				query.Set("start_date", begin)
				query.Set("end_date", end)
			}
			err = c.GetJSON(ctx, "/publisher/stat", query, &out)
		}
		if err != nil {
			return nil, SettlementTotals{}, analyticsError(err)
		}
		if out.Ret != 0 {
			return nil, SettlementTotals{}, &APIError{ErrCode: out.Ret}
		}
		if out.Base.Ret != 0 {
			return nil, SettlementTotals{}, &APIError{ErrCode: out.Base.Ret}
		}
		switch action {
		case settlementAction, "publisher_settlement":
			out.List = out.Bills
		case "get_adunit_list":
			out.List = out.Inventory
		}
		if out.Total == nil {
			return nil, SettlementTotals{}, errors.New("微信广告响应缺少总条数")
		}
		if page == 1 {
			total = *out.Total
			totals = out.SettlementTotals
		}
		rows = append(rows, out.List...)
		if *out.Total != total || len(rows) > total || len(out.List) == 0 && len(rows) < total {
			return nil, SettlementTotals{}, errors.New("微信广告分页不完整")
		}
		if len(rows) == total {
			return rows, totals, nil
		}
	}
}
