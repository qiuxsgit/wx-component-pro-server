package projectmcp

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/analytics"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

type statQuery struct {
	filter             analytics.Filter
	route, scope, view string
	paged              bool
}

// The MCP names and their optional arguments form a closed set. Never accept a route as input.
func (a access) statRequest(name string, raw json.RawMessage) (statQuery, error) {
	var q statQuery
	fields, err := parseExtra(name, raw)
	if err != nil {
		return q, err
	}
	var p struct {
		AppID, Scope, View, Metric, Group, Slot, Source, ID, End string
		Project                                                  string `json:"project_id"`
		Page, Limit, Days                                        int
	}
	if json.Unmarshal(raw, &p) != nil {
		return q, project.ErrInput
	}
	for _, b := range fields {
		if b[0] == '"' {
			var v string
			if json.Unmarshal(b, &v) != nil || strings.TrimSpace(v) == "" {
				return q, project.ErrInput
			}
		}
	}
	tool := statTools[name]
	view := p.View
	if !slices.Contains(tool.views, view) {
		return q, project.ErrInput
	}
	if p.Scope == "" {
		p.Scope = tool.scopes()[0]
	}
	if !slices.Contains(tool.scopes(), p.Scope) {
		return q, project.ErrInput
	}
	q.view, q.scope = view, p.Scope
	sources := name == "get_mp_traffic_sources" || name == "get_oa_read_sources"
	metric := view == "metric" || view == "trend" && !sources
	if metric != (p.Metric != "") || metric && !slices.Contains(statMetrics[tool.domain], p.Metric) {
		return q, project.ErrInput
	}
	if (sources && (view == "accounts" || view == "trend")) != (p.Source != "") {
		return q, project.ErrInput
	}
	if (view == "detail") != (p.ID != "") || (view == "detail" || view == "account" || view == "efficiency") && p.AppID == "" {
		return q, project.ErrInput
	}
	if (view == "contributions") != (p.Group != "") || (p.Group != "" && p.Group != "account" && p.Group != "slot") {
		return q, project.ErrInput
	}
	if p.Slot != "" && view != "units" && p.Group != "account" {
		return q, project.ErrInput
	}
	if p.Scope == "ads" && (view == "inventory" || view == "daily") {
		return q, project.ErrInput
	}
	if view == "projects" && (p.End != "" || fields["days"] != nil || p.AppID != "" || p.Project != "") {
		return q, project.ErrInput
	}
	if (view == "inventory" || name == "get_mp_portrait") && fields["days"] != nil {
		return q, project.ErrInput
	}

	q.paged = view != "metric" && view != "trend" && view != "summary" && view != "account" && view != "efficiency"
	if !q.paged && (fields["page"] != nil || fields["limit"] != nil) {
		return q, project.ErrInput
	}
	if fields["page"] == nil {
		p.Page = 1
	}
	if fields["limit"] == nil {
		p.Limit = 20
	}
	if fields["days"] == nil {
		p.Days = 14
	}
	if p.Page < 1 || p.Page > 1000000 || p.Limit < 1 || p.Limit > 50 || !slices.Contains([]int{7, 14, 30}, p.Days) {
		return q, project.ErrInput
	}
	yesterday := time.Now().In(time.FixedZone("Asia/Shanghai", 8*3600)).AddDate(0, 0, -1).Format(time.DateOnly)
	if p.End == "" {
		p.End = yesterday
	}
	if _, err := time.Parse(time.DateOnly, p.End); err != nil || p.End > yesterday {
		return q, project.ErrInput
	}

	f := analytics.Filter{Kind: "mp", AppID: p.AppID, End: p.End, Days: p.Days, Page: p.Page, Limit: p.Limit, Metric: p.Metric, Source: p.Source, Slot: p.Slot, Group: p.Group, ID: p.ID, Owner: a.role == tenantperm.RoleOwner, Assigned: a.role == tenantperm.RoleUser}
	if p.Project != "" {
		pid, e := strconv.ParseInt(p.Project, 10, 64)
		if e != nil || pid < 1 || id(pid) != p.Project {
			return q, project.ErrInput
		}
		if !a.projectStats() {
			return q, tenant.ErrForbidden
		}
		f.ProjectID = pid
	}
	for _, t := range a.accounts {
		if (f.AppID == "" || t.AppID == f.AppID) && a.permitsStat(t, name, p.Scope, view, f.Metric) {
			f.AllowedAppIDs = append(f.AllowedAppIDs, t.AppID)
		}
	}
	if len(f.AllowedAppIDs) == 0 {
		return q, tenant.ErrForbidden
	}

	switch p.Scope {
	case "mp":
		f.MP = true
	case "oa":
		f.Kind = "oa"
		f.OA = true
	default:
		f.Ads = true
		f.MP = view == "efficiency"
	}
	switch {
	case name == syncStatus:
		if f.Ads {
			f.Scope = p.Scope
		}
		q.route = "sync/" + view
		if view == "summary" {
			q.route = "sync/status"
		}
	case sources:
		q.route = "sources/" + view
	case view == "metric":
		q.route = "metrics/" + f.Metric
	case view == "follow_sources":
		q.route = "follow-sources"
	case view == "account":
		q.route = "accounts/:appid"
	case view == "list":
		q.route = "settlements"
	case view == "detail":
		q.route = "settlements/:id"
	case view == "":
		q.route = strings.TrimPrefix(name, "get_mp_")
	default:
		q.route = view
	}
	if tool.domain == adStats {
		q.route = p.Scope + "/" + q.route
	}
	q.filter = f
	return q, nil
}

func (d Services) queryStats(ctx context.Context, s *project.Store, i project.Identity, q statQuery) (any, error) {
	f := q.filter
	f.TenantID, f.UserID = i.TenantID, i.UserID
	if f.ProjectID != 0 || q.view == "projects" {
		projects, err := s.AnalyticsProjects(ctx, i)
		if err != nil {
			return nil, err
		}
		if q.view == "projects" {
			start := min((f.Page-1)*f.Limit, len(projects))
			return map[string]any{"scope": q.scope, "view": q.view, "page": f.Page, "limit": f.Limit, "total": len(projects), "items": projects[start:min(start+f.Limit, len(projects))]}, nil
		}
		if !slices.ContainsFunc(projects, func(p project.AnalyticsProject) bool { return p.ID == id(f.ProjectID) }) {
			return nil, tenant.ErrForbidden
		}
	}
	if d.Analytics == nil {
		return nil, errors.New("analytics unavailable")
	}
	r, err := d.Analytics.Query(ctx, f, q.route)
	if errors.Is(err, analytics.ErrInput) {
		return nil, project.ErrInput
	}
	if err != nil {
		return nil, err
	}
	return q.response(r), nil
}

func (q statQuery) response(r analytics.Result) map[string]any {
	f := q.filter
	out := map[string]any{"scope": q.scope, "end": f.End, "state": r.State, "total": r.Total}
	if q.view != "" {
		out["view"] = q.view
	}
	if f.AppID != "" {
		out["appid"] = f.AppID
	}
	if f.ProjectID != 0 {
		out["project_id"] = id(f.ProjectID)
	}
	if f.Source != "" {
		out["source"] = f.Source
	}
	if f.Group != "" {
		out["group"] = f.Group
	}
	if f.Slot != "" {
		out["slot"] = f.Slot
	}
	if f.ID != "" {
		out["id"] = f.ID
	}
	if r.Message != "" {
		out["message"] = r.Message
	}
	if r.UpdatedAt != "" {
		out["updated_at"] = r.UpdatedAt
	}
	if r.Samples != nil {
		out["samples"] = r.Samples
	}
	if q.route != "portrait" && q.view != "inventory" {
		end, _ := time.Parse(time.DateOnly, f.End)
		out["days"] = f.Days
		out["begin"] = end.AddDate(0, 0, 1-f.Days).Format(time.DateOnly)
		if q.view == "metric" || q.view == "trend" || q.view == "comparison" || q.view == "accounts" || q.view == "summary" || f.Ads && (q.view == "contributions" || q.view == "account" || q.view == "units") {
			out["previous_begin"] = end.AddDate(0, 0, 1-2*f.Days).Format(time.DateOnly)
			out["previous_end"] = end.AddDate(0, 0, -f.Days).Format(time.DateOnly)
		}
	}
	if q.paged {
		out["page"], out["limit"] = f.Page, f.Limit
	}
	if strings.HasPrefix(q.route, "sync/") {
		out["target_total"], out["queried"], out["covered"], out["blocked"] = r.TargetTotal, r.Queried, r.Covered, r.Blocked
		if q.view == "accounts" {
			out["items"] = r.Items
		}
		return out
	}
	if f.Metric != "" {
		out["metric"] = f.Metric
	}
	if q.view == "metric" || q.view == "trend" {
		out["value"], out["previous"], out["change"] = r.Value, r.Previous, r.Change
		out["points"], out["covered"] = r.Points, r.Covered
	} else {
		out["items"] = r.Items
		if r.Value != nil {
			out["value"] = r.Value
		}
	}
	out["units"] = q.units(r)
	return out
}

// Machine-readable scales accompany the numbers. Tool prose is managed separately.
func (q statQuery) units(r analytics.Result) map[string]string {
	f := q.filter
	unit := func(k string) string {
		switch k {
		case "change", "rate", "share_pct", "ctr", "exposure_rate":
			return "percent"
		case "finish":
			return "ratio"
		case "arpu":
			return "CNY/active_user_day"
		case "per_user_exposure":
			return "impressions/active_user_day"
		case "per_thousand_visits":
			return "CNY/1000_visits"
		case "ecpm":
			return "CNY/1000_impressions"
		case "income":
			return "CNY"
		case "stay", "stay_time_uv", "stay_time_session", "duration_min", "duration_max":
			return "seconds"
		case "days":
			return "days"
		case "visit_depth":
			return "pages/session"
		case "mp_visit_uv_daily_avg", "oa_read_daily_avg", "oa_share_daily_avg":
			return "users/day"
		case "oa_new_user", "oa_cancel_user", "mp_visit_uv_new", "uv", "share_uv", "read", "base", "count":
			return "users"
		case "reads", "sessions":
			return k
		case "share":
			if f.OA {
				return "users"
			}
		}
		return "count"
	}
	units := map[string]string{}
	primary := f.Metric
	if primary == "" {
		switch {
		case strings.HasPrefix(q.route, "sources/"):
			if f.OA {
				primary = "reads"
			} else {
				primary = "sessions"
			}
		case f.Ads:
			primary = "income"
		case q.view == "follow_sources":
			primary = "oa_new_user"
		case f.OA:
			primary = "oa_read_daily_avg"
		default:
			primary = "mp_visit_uv_daily_avg"
		}
	}
	base := unit(primary)

	if q.view == "metric" || q.view == "trend" {
		units["value"], units["previous"], units["change"] = base, base, "percent"
	}
	if r.Value != nil {
		units["value"] = base
	}
	for _, item := range r.Items {
		for k := range item.Values {
			if k == "value" || k == "previous" || k == "count" && strings.HasPrefix(q.route, "sources/") {
				units[k] = base
			} else {
				units[k] = unit(k)
			}
		}
	}
	return units
}
