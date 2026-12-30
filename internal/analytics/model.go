// Package analytics stores and queries workspace statistics by ownership generation.
package analytics

import (
	"errors"
	"slices"
	"strings"
	"time"
)

var ErrInput = errors.New("请检查分析范围、日期或指标")
var zone = time.FixedZone("Asia/Shanghai", 8*60*60)

type Day struct {
	WeChatCode  int                `json:"wx_code,omitempty"`
	AttemptedAt time.Time          `json:"-"`
	Attempt     string             `json:"-"`
	Message     string             `json:"-"`
	Updated     time.Time          `json:"-"`
	Date        string             `json:"date"`
	Kind        string             `json:"kind"`
	Values      map[string]float64 `json:"values,omitempty"`
	Groups      map[string][]Item  `json:"groups,omitempty"`
	State       string             `json:"state"`
}
type Item struct {
	Samples     map[string]Sample  `json:"samples,omitempty"`
	ID          string             `json:"id,omitempty"`
	Name        string             `json:"name,omitempty"`
	AppID       string             `json:"appid,omitempty"`
	Kind        string             `json:"kind,omitempty"`
	Rule        string             `json:"rule,omitempty"`
	Title       string             `json:"title,omitempty"`
	Description string             `json:"description,omitempty"`
	State       string             `json:"state,omitempty"`
	Message     string             `json:"message,omitempty"`
	Values      map[string]float64 `json:"values,omitempty"`
	Labels      map[string]string  `json:"labels,omitempty"`
}
type Point struct {
	Date         string   `json:"date"`
	PreviousDate string   `json:"previous_date"`
	Value        *float64 `json:"value"`
	Previous     *float64 `json:"previous"`
}
type Progress struct {
	Type      string `json:"type"`
	Total     int    `json:"total"`
	Completed int    `json:"completed"`
	Name      string `json:"name,omitempty"`
	AppID     string `json:"appid,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Begin     string `json:"begin,omitempty"`
	End       string `json:"end,omitempty"`
	Step      int    `json:"step,omitempty"`
	Steps     int    `json:"steps,omitempty"`
	Message   string `json:"message,omitempty"`
	State     string `json:"state,omitempty"`
}
type Result struct {
	missingTarget bool
	TargetTotal   int               `json:"target_total,omitempty"`
	Samples       map[string]Sample `json:"samples,omitempty"`
	Events        <-chan Progress   `json:"-"`
	State         string            `json:"state"`
	Message       string            `json:"message,omitempty"`
	End           string            `json:"end"`
	UpdatedAt     string            `json:"updated_at,omitempty"`
	Blocked       int               `json:"blocked,omitempty"`
	Queried       int               `json:"queried"`
	Covered       int               `json:"covered"`
	Total         int               `json:"total"`
	Running       bool              `json:"running"`
	Value         *float64          `json:"value"`
	Previous      *float64          `json:"previous"`
	Change        *float64          `json:"change"`
	Points        []Point           `json:"points,omitempty"`
	Items         []Item            `json:"items"`
}
type Access struct{ MP, OA, Ads bool }
type Filter struct {
	// AllowedAppIDs 限制个人 MCP 的可读账号。nil 沿用看板范围，空切片不允许任何账号。
	AllowedAppIDs []string
	Access
	publisher                                                      bool
	TenantID, UserID, ProjectID                                    int64
	Owner, Assigned                                                bool
	AppID, Kind, End, Metric, Group, Slot, Scope, Rule, Source, ID string
	Days, Page, Limit                                              int
}

func (f Filter) date(offset int) string {
	t, _ := time.Parse(time.DateOnly, f.End)
	return t.AddDate(0, 0, offset).Format(time.DateOnly)
}

type Account struct {
	TenantID             int64
	AppID, Name, Binding string
	Type                 int
	Verified             bool
	FuncIDs              []int
	Authorized           time.Time
	Days                 []Day
	publisher            bool
	denied               map[string]bool
}

func (a Account) permits(k string) bool {
	if a.denied[k] {
		return false
	}
	if strings.HasPrefix(k, "publisher_") || a.publisher && adKind(k) {
		return a.Type == 2
	}
	var perm int
	switch k {
	case "oa", "articles":
		perm = 7
	case "fans":
		perm = 2
	case "ads", "units", "settlements":
		perm = 135
	default:
		perm = 18
	}
	if a.Type == 1 {
		return a.Verified && (perm == 7 || perm == 2) && slices.Contains(a.FuncIDs, perm)
	}
	return perm >= 18 && slices.Contains(a.FuncIDs, perm)
}
func adKind(k string) bool {
	return k == "ads" || k == "units" || k == "settlements" || k == "inventory"
}
func (a Account) blockedReason(kind string) string {
	if a.Type == 1 {
		if !a.Verified {
			return "公众号未认证，暂不支持统计"
		}
		if kind == "fans" {
			return "未授权关注统计（权限集 2）"
		}
		if kind == "oa" || kind == "articles" {
			return "未授权内容统计（权限集 7）"
		}
		return "未授权公众号统计（权限集 2、7）"
	}
	if kind == "ads" || kind == "units" || kind == "settlements" {
		return "未授权流量主代运营（权限集 135）"
	}
	return "未授权小程序数据分析（权限集 18）"
}
func kindOf(metric string) string {
	switch metric {
	case "mp_visit_uv_daily_avg", "mp_visit_pv", "mp_visit_uv_new", "mp_session_cnt":
		return "mp"
	case "oa_read_daily_avg", "oa_share_daily_avg":
		return "oa"
	case "oa_new_user", "oa_cancel_user":
		return "fans"
	case "income", "ecpm", "ctr", "exposure":
		return "ads"
	}
	return ""
}
func (f Filter) allowed(route string) bool {
	switch {
	case strings.HasPrefix(route, "ads/"):
		return f.Ads && (f.MP || route != "ads/efficiency" && !strings.Contains(route, "traffic_income"))
	case strings.HasPrefix(route, "metrics/") || route == "trend":
		m := f.Metric
		if route != "trend" {
			m = strings.TrimPrefix(route, "metrics/")
		}
		k := kindOf(m)
		return k == "mp" && f.MP || (k == "oa" || k == "fans") && f.OA
	case route == "articles" || route == "follow-sources":
		return f.OA
	case route == "engagement" || route == "retention" || route == "pages" || route == "portrait":
		return f.MP
	case strings.HasPrefix(route, "sync") && f.Scope == "ads":
		return f.Ads
	case route == "insights" && f.Kind == "":
		return f.MP || f.OA || f.Ads
	default:
		return f.Kind == "mp" && f.MP || f.Kind == "oa" && f.OA || f.Kind == "" && (f.MP || f.OA)
	}
}
