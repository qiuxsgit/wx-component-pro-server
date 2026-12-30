package projectmcp

import (
	"slices"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

const (
	mpStats       = "mp.analytics"
	oaStats       = "oa.workspace_analytics"
	adStats       = "mp.ad_revenue"
	projectFilter = "analytics.project_filter"
	syncStatus    = "get_analytics_sync_status"
)

var domains = []string{mpStats, oaStats, adStats}

type statTool struct {
	domain string
	views  []string
}

var statTools = map[string]statTool{
	"get_mp_analytics":       {mpStats, []string{"metric", "trend", "accounts", "engagement"}},
	"get_mp_traffic_sources": {mpStats, []string{"distribution", "comparison", "trend", "accounts"}},
	"get_mp_retention":       {mpStats, []string{""}},
	"get_mp_pages":           {mpStats, []string{""}},
	"get_mp_portrait":        {mpStats, []string{""}},
	"get_oa_analytics":       {oaStats, []string{"metric", "trend", "accounts", "articles", "follow_sources"}},
	"get_oa_read_sources":    {oaStats, []string{"distribution", "comparison", "trend", "accounts"}},
	"get_ad_revenue":         {adStats, []string{"metric", "trend", "contributions", "account", "efficiency", "daily"}},
	"get_ad_units":           {adStats, []string{"units", "inventory"}},
	"get_ad_settlements":     {adStats, []string{"list", "detail"}},
	syncStatus:               {"", []string{"summary", "accounts", "projects"}},
}

var statMetrics = map[string][]string{
	mpStats: {"mp_visit_uv_daily_avg", "mp_visit_pv", "mp_visit_uv_new", "mp_session_cnt"},
	oaStats: {"oa_read_daily_avg", "oa_share_daily_avg", "oa_new_user", "oa_cancel_user"},
	adStats: {"income", "exposure", "ecpm", "ctr"},
}

func (tool statTool) scopes() []string {
	switch tool.domain {
	case mpStats:
		return []string{"mp"}
	case oaStats:
		return []string{"oa"}
	case adStats:
		return []string{"publisher", "ads"}
	default:
		return []string{"mp", "oa", "publisher", "ads"}
	}
}

func (a access) projectStats() bool {
	return slices.Contains(a.token.Grants, projectFilter) && a.has(tenantperm.ProjectRead) && (a.token.All || len(a.token.ProjectIDs) > 0)
}

func (a access) statDomain(t target, scope string) bool {
	if t.Status != 1 || t.Binding == "" || !a.token.AllowsAppID(t.AppID) {
		return false
	}
	switch scope {
	case "mp":
		return t.Kind == 2 && slices.Contains(a.token.Grants, mpStats) && a.has(tenantperm.MPAnalyticsView)
	case "oa":
		return t.Kind == 1 && slices.Contains(a.token.Grants, oaStats) && a.has(tenantperm.OfficialAnalyticsView)
	case "ads", "publisher":
		return t.Kind == 2 && (scope == "publisher" || a.agency) && slices.Contains(a.token.Grants, adStats) && a.has(tenantperm.MPAdRevenueView)
	}
	return false
}

// Status can explain missing WeChat grants, but only inside the requested domain.
func (a access) permitsStat(t target, name, scope, view, metric string) bool {
	if !a.statDomain(t, scope) {
		return false
	}
	if name == syncStatus {
		return view != "projects" || a.projectStats()
	}
	switch scope {
	case "mp":
		return slices.Contains(t.Funcs, 18)
	case "oa":
		if !t.Verified {
			return false
		}
		reads, fans := slices.Contains(t.Funcs, 7), slices.Contains(t.Funcs, 2)
		if name == "get_oa_read_sources" || view == "articles" {
			return reads
		}
		if view == "follow_sources" || metric == "oa_new_user" || metric == "oa_cancel_user" {
			return fans
		}
		if metric != "" {
			return reads
		}
		return reads || fans
	case "ads", "publisher":
		if scope == "ads" && (!slices.Contains(t.Funcs, 135) || view == "daily" || view == "inventory") {
			return false
		}
		return view != "efficiency" || (a.statDomain(t, "mp") && slices.Contains(t.Funcs, 18))
	}
	return false
}

func (tool statTool) allowed(a access, name string, t target) bool {
	// Every domain has a base view. Efficiency and project filtering are additional rights.
	for _, scope := range tool.scopes() {
		if a.permitsStat(t, name, scope, "", "") {
			return true
		}
	}
	return false
}

func (tool statTool) schema(a access, name string, props map[string]any) {
	if !a.projectStats() {
		delete(props, "project_id")
	}
	options := map[string][]string{"view": tool.views, "scope": tool.scopes(), "metric": statMetrics[tool.domain]}
	for key, choices := range options {
		if _, ok := props[key]; !ok {
			continue
		}
		values := []string{}
		for _, choice := range choices {
			for _, scope := range tool.scopes() {
				if key == "scope" && scope != choice {
					continue
				}
				view, metric := "", ""
				if key == "view" {
					view = choice
				}
				if key == "metric" {
					metric = choice
				}
				if slices.ContainsFunc(a.accounts, func(t target) bool { return a.permitsStat(t, name, scope, view, metric) }) {
					values = append(values, choice)
					break
				}
			}
		}
		props[key] = map[string]any{"type": "string", "enum": values}
	}
}
