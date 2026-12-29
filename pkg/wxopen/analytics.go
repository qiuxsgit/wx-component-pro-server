package wxopen

import (
	"context"
	"errors"
	"net/url"
)

// 统计接口只向上层传递微信错误码，避免错误原文夹带凭据或主体信息。
func analyticsError(err error) error {
	var api *APIError
	if errors.As(err, &api) {
		return &APIError{ErrCode: api.ErrCode}
	}
	return err
}

func (c *Client) dailyData(ctx context.Context, token, method, date string, out any) error {
	body := map[string]string{"begin_date": date, "end_date": date}
	err := c.PostJSON(ctx, "/datacube/getweanalysisappid"+method, url.Values{"access_token": {token}}, body, out)
	return analyticsError(err)
}

// 数值用指针区分未返回和有效零值。
type VisitTrend struct {
	Date        string   `json:"ref_date"`
	Sessions    *float64 `json:"session_cnt"`
	PV          *float64 `json:"visit_pv"`
	UV          *float64 `json:"visit_uv"`
	New         *float64 `json:"visit_uv_new"`
	StayUV      *float64 `json:"stay_time_uv"`
	StaySession *float64 `json:"stay_time_session"`
	Depth       *float64 `json:"visit_depth"`
}

func (c *Client) DailyVisitTrend(ctx context.Context, token, date string) ([]VisitTrend, error) {
	var out struct {
		List []VisitTrend `json:"list"`
	}
	err := c.dailyData(ctx, token, "dailyvisittrend", date, &out)
	return out.List, err
}

type VisitCount struct {
	Key   *int     `json:"key"`
	Value *float64 `json:"value"`
}

type VisitDistribution struct {
	Date string `json:"ref_date"`
	List []struct {
		Index string       `json:"index"`
		Items []VisitCount `json:"item_list"`
	} `json:"list"`
}

func (c *Client) VisitDistribution(ctx context.Context, token, date string) (VisitDistribution, error) {
	var out VisitDistribution
	err := c.dailyData(ctx, token, "visitdistribution", date, &out)
	return out, err
}

type DailyRetention struct {
	Date   string       `json:"ref_date"`
	New    []VisitCount `json:"visit_uv_new"`
	Active []VisitCount `json:"visit_uv"`
}

func (c *Client) DailyRetention(ctx context.Context, token, date string) (DailyRetention, error) {
	var out DailyRetention
	err := c.dailyData(ctx, token, "dailyretaininfo", date, &out)
	return out, err
}

type VisitPages struct {
	Date string `json:"ref_date"`
	List []struct {
		Path    string   `json:"page_path"`
		PV      *float64 `json:"page_visit_pv"`
		UV      *float64 `json:"page_visit_uv"`
		Stay    *float64 `json:"page_staytime_pv"`
		Entry   *float64 `json:"entrypage_pv"`
		Exit    *float64 `json:"exitpage_pv"`
		Share   *float64 `json:"page_share_pv"`
		ShareUV *float64 `json:"page_share_uv"`
	} `json:"list"`
}

func (c *Client) VisitPages(ctx context.Context, token, date string) (VisitPages, error) {
	var out VisitPages
	err := c.dailyData(ctx, token, "visitpage", date, &out)
	return out, err
}

type Portrait map[string][]struct {
	ID    *int     `json:"id"`
	Name  string   `json:"name"`
	Value *float64 `json:"value"`
}

type UserPortrait struct {
	Date   string   `json:"ref_date"`
	New    Portrait `json:"visit_uv_new"`
	Active Portrait `json:"visit_uv"`
}

func (c *Client) DailyPortrait(ctx context.Context, token, date string) (UserPortrait, error) {
	var out UserPortrait
	err := c.dailyData(ctx, token, "userportrait", date, &out)
	return out, err
}
