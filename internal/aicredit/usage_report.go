package aicredit

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// UsageFilter uses an inclusive lower bound and an exclusive upper bound.
type UsageFilter struct {
	From, Until                  time.Time
	WorkspaceID, AgentID, UserID *int64
	Model, Source                string
	Limit, Offset                int
}

type UsageRecord struct {
	ID              int64           `json:"id,string"`
	WorkspaceID     int64           `json:"workspace_id,string"`
	WorkspaceName   string          `json:"workspace_name"`
	UserID          int64           `json:"user_id,string"`
	UserName        string          `json:"user_name"`
	AgentID         int64           `json:"agent_id,string"`
	AgentName       string          `json:"agent_name"`
	ProviderID      int64           `json:"provider_id,string"`
	ProviderName    string          `json:"provider_name"`
	Model           string          `json:"model"`
	Operation       string          `json:"operation"`
	RoundNo         int             `json:"round_no"`
	RunKey          string          `json:"run_key"`
	CreditID        *int64          `json:"credit_id,string"`
	StartedAt       time.Time       `json:"started_at"`
	FinishedAt      *time.Time      `json:"finished_at"`
	RequestID       string          `json:"request_id"`
	Source          string          `json:"source"`
	Cost            *string         `json:"cost"`
	InputTokens     *string         `json:"input_tokens"`
	OutputTokens    *string         `json:"output_tokens"`
	CacheHitTokens  *string         `json:"cache_hit_tokens"`
	CacheMissTokens *string         `json:"cache_miss_tokens"`
	ReasoningTokens *string         `json:"reasoning_tokens"`
	InputImages     *string         `json:"input_images"`
	OutputImages    *string         `json:"output_images"`
	Markup          *string         `json:"markup"`
	Quote           json.RawMessage `json:"quote"`
	State           string          `json:"state"`
	ChargedPoints   *string         `json:"charged_points"`
}

type UsageMetrics struct {
	Calls          int64   `json:"calls"`
	UnknownCount   int64   `json:"unknown_count"`
	Cost           *string `json:"cost"`
	EstimatedCost  string  `json:"estimated_cost"`
	InputTokens    *string `json:"input_tokens"`
	OutputTokens   *string `json:"output_tokens"`
	CacheHitTokens *string `json:"cache_hit_tokens"`
	OutputImages   *string `json:"output_images"`
	InputCount     int64   `json:"input_count"`
	OutputCount    int64   `json:"output_count"`
	CacheHitCount  int64   `json:"cache_hit_count"`
}

type UsageSummary struct {
	UsageMetrics
	ChargedPoints string `json:"charged_points"`
}

type UsageDay struct {
	UsageMetrics
	Date string `json:"date"`
}

type UsageGroup struct {
	UsageMetrics
	WorkspaceID   *int64 `json:"workspace_id,string,omitempty"`
	WorkspaceName string `json:"workspace_name,omitempty"`
	UserID        *int64 `json:"user_id,string,omitempty"`
	UserName      string `json:"user_name,omitempty"`
	AgentID       *int64 `json:"agent_id,string,omitempty"`
	AgentName     string `json:"agent_name,omitempty"`
}

type UsageAnalysis struct {
	Summary UsageSummary `json:"summary"`
	Days    []UsageDay   `json:"days"`
	Groups  []UsageGroup `json:"groups"`
}

type UsageOption struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type UsageOptions struct {
	Workspaces []UsageOption `json:"workspaces"`
	Agents     []UsageOption `json:"agents"`
	Users      []UsageOption `json:"users"`
	Models     []UsageOption `json:"models"`
}

const (
	usageWorkspaceName = `COALESCE(t.name,CONCAT('工作空间 #',u.tenant_id))`
	usageUserName      = `COALESCE(NULLIF(ac.nickname,''),CASE WHEN ac.phone REGEXP '^1[3-9][0-9]{9}$'
		THEN CONCAT(LEFT(ac.phone,3),'****',RIGHT(ac.phone,4)) END,CONCAT('账号 #',u.actor_id))`
	usageAgentName = `COALESCE(NULLIF(u.agent_name,''),IF(u.agent_id=0,'无 Agent',CONCAT('Agent #',u.agent_id)))`
	usageNamesJoin = ` LEFT JOIN tenant t ON t.id=u.tenant_id LEFT JOIN account ac ON ac.id=u.actor_id`
	usageAgentJoin = ` LEFT JOIN oa_ai_agent a ON a.id=u.agent_id`
	usageFrom      = ` FROM oa_ai_usage u`
	usageSelect    = `SELECT u.id,u.tenant_id,` + usageWorkspaceName + `,u.actor_id,` + usageUserName + `,u.agent_id,` + usageAgentName + `,
		u.provider_id,u.provider_name,u.model,u.operation,u.round_no,u.run_key,u.credit_id,u.started_at,u.finished_at,u.request_id,
		u.source,u.cost,u.input_tokens,u.output_tokens,u.cache_hit_tokens,u.cache_miss_tokens,u.reasoning_tokens,
		u.input_images,u.output_images,u.markup,u.quote,
		CASE WHEN u.finished_at IS NULL AND u.deadline_at<=? THEN 'interrupted'
			WHEN e.state IN ('settled','released','pending') THEN e.state
			WHEN u.finished_at IS NULL OR e.state='running' THEN 'running' ELSE 'disabled' END,
		CASE WHEN e.state IN ('settled','released') THEN e.points END` + usageFrom + usageNamesJoin + ` LEFT JOIN oa_credit_entry e ON e.id=u.credit_id`
)

func reportWhere(f UsageFilter) (string, []any) {
	where := ` WHERE u.started_at>=? AND u.started_at<?`
	args := []any{f.From.UnixMilli(), f.Until.UnixMilli()}
	if f.WorkspaceID != nil {
		where += ` AND u.tenant_id=?`
		args = append(args, *f.WorkspaceID)
	}
	if f.AgentID != nil {
		where += ` AND u.agent_id=?`
		args = append(args, *f.AgentID)
	}
	if f.UserID != nil {
		where += ` AND u.actor_id=?`
		args = append(args, *f.UserID)
	}
	if f.Model != "" {
		where += ` AND u.model=?`
		args = append(args, f.Model)
	}
	if f.Source != "" {
		where += ` AND u.source=?`
		args = append(args, f.Source)
	}
	return where, args
}

func readUsageRecord(row interface{ Scan(...any) error }) (UsageRecord, error) {
	var item UsageRecord
	var started int64
	var finished *int64
	var quote []byte
	if err := row.Scan(&item.ID, &item.WorkspaceID, &item.WorkspaceName, &item.UserID, &item.UserName, &item.AgentID, &item.AgentName,
		&item.ProviderID, &item.ProviderName, &item.Model, &item.Operation, &item.RoundNo, &item.RunKey, &item.CreditID, &started,
		&finished, &item.RequestID, &item.Source, &item.Cost, &item.InputTokens, &item.OutputTokens, &item.CacheHitTokens,
		&item.CacheMissTokens, &item.ReasoningTokens, &item.InputImages, &item.OutputImages, &item.Markup, &quote, &item.State, &item.ChargedPoints); err != nil {
		return item, err
	}
	item.StartedAt = time.UnixMilli(started).UTC()
	if finished != nil {
		at := time.UnixMilli(*finished).UTC()
		item.FinishedAt = &at
	}
	item.Quote = quote
	return item, nil
}

func (r *Repository) ListUsage(ctx context.Context, f UsageFilter) ([]UsageRecord, int64, error) {
	where, args := reportWhere(f)
	var total int64
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*)`+usageFrom+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	selectArgs := append([]any{time.Now().UnixMilli()}, args...)
	rows, err := r.db.QueryContext(ctx, usageSelect+where+` ORDER BY u.started_at DESC,u.id DESC LIMIT ? OFFSET ?`, append(selectArgs, f.Limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close() //nolint:errcheck // Read-only cursor.
	items := make([]UsageRecord, 0, f.Limit)
	for rows.Next() {
		item, err := readUsageRecord(rows)
		if err != nil {
			return nil, 0, err
		}
		items = append(items, item)
	}
	return items, total, rows.Err()
}

func (r *Repository) UsageDetail(ctx context.Context, id int64) (UsageRecord, error) {
	item, err := readUsageRecord(r.db.QueryRowContext(ctx, usageSelect+` WHERE u.id=?`, time.Now().UnixMilli(), id))
	if errors.Is(err, sql.ErrNoRows) {
		return item, ErrNotFound
	}
	return item, err
}

const usageMetricsSelect = `COUNT(*),COUNT(*)-COUNT(u.cost),SUM(u.cost),COALESCE(SUM(CASE WHEN u.source='estimated' THEN u.cost END),0),
	SUM(u.input_tokens),SUM(u.output_tokens),SUM(u.cache_hit_tokens),SUM(u.output_images),COUNT(u.input_tokens),COUNT(u.output_tokens),COUNT(u.cache_hit_tokens)`

func (m *UsageMetrics) destinations() []any {
	return []any{&m.Calls, &m.UnknownCount, &m.Cost, &m.EstimatedCost, &m.InputTokens, &m.OutputTokens,
		&m.CacheHitTokens, &m.OutputImages, &m.InputCount, &m.OutputCount, &m.CacheHitCount}
}

const (
	beijingOffsetMillis = 8 * 60 * 60 * 1000
	dayMillis           = 24 * 60 * 60 * 1000
	beijingUsageDay     = `(u.started_at+28800000) DIV 86400000`
)

func (r *Repository) AnalyzeUsage(ctx context.Context, f UsageFilter, group string) (UsageAnalysis, error) {
	var report UsageAnalysis
	where, args := reportWhere(f)
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return report, err
	}
	defer tx.Rollback() //nolint:errcheck // Read-only snapshot.
	if err := tx.QueryRowContext(ctx, `SELECT `+usageMetricsSelect+usageFrom+where, args...).Scan(report.Summary.destinations()...); err != nil {
		return report, err
	}
	const pointsSelect = `SELECT COALESCE(SUM(e.points),0) FROM oa_credit_entry e JOIN (SELECT DISTINCT u.credit_id`
	if err := tx.QueryRowContext(ctx, pointsSelect+usageFrom+where+`) matched ON matched.credit_id=e.id WHERE e.state='settled'`, args...).
		Scan(&report.Summary.ChargedPoints); err != nil {
		return report, err
	}
	report.Days, err = usageDays(ctx, tx, f, where, args)
	if err != nil {
		return report, err
	}
	report.Groups, err = usageGroups(ctx, tx, group, where, args)
	return report, err
}

func usageDays(ctx context.Context, tx *sql.Tx, f UsageFilter, where string, args []any) ([]UsageDay, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+beijingUsageDay+`,`+usageMetricsSelect+usageFrom+where+` GROUP BY 1 ORDER BY 1`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // Read-only cursor.
	byDay := make(map[int64]UsageMetrics)
	for rows.Next() {
		var day int64
		var metrics UsageMetrics
		if err := rows.Scan(append([]any{&day}, metrics.destinations()...)...); err != nil {
			return nil, err
		}
		byDay[day] = metrics
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	days := make([]UsageDay, 0)
	zero := "0"
	for i := (f.From.UnixMilli() + beijingOffsetMillis) / dayMillis; i < (f.Until.UnixMilli()+beijingOffsetMillis)/dayMillis; i++ {
		metrics, ok := byDay[i]
		if !ok {
			metrics = UsageMetrics{Cost: &zero, EstimatedCost: zero}
		}
		days = append(days, UsageDay{UsageMetrics: metrics, Date: time.UnixMilli(i * dayMillis).UTC().Format(time.DateOnly)})
	}
	return days, nil
}

const usageGroupAgentName = `COALESCE(MAX(a.name),MAX(` + usageAgentName + `))`

func usageGroups(ctx context.Context, tx *sql.Tx, group, where string, args []any) ([]UsageGroup, error) {
	var identity, joins, fields string
	switch group {
	case "agent":
		identity, joins, fields = `u.agent_id,`+usageGroupAgentName, usageAgentJoin, `u.agent_id`
	case "workspace":
		identity, joins, fields = `u.tenant_id,MAX(`+usageWorkspaceName+`)`, usageNamesJoin, `u.tenant_id`
	case "user":
		identity = `u.actor_id,MAX(` + usageUserName + `),u.tenant_id,MAX(` + usageWorkspaceName + `),u.agent_id,` + usageGroupAgentName
		joins, fields = usageNamesJoin+usageAgentJoin, `u.actor_id,u.tenant_id,u.agent_id`
	default:
		return nil, ErrInput
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+identity+`,`+usageMetricsSelect+usageFrom+joins+where+` GROUP BY `+fields+` ORDER BY SUM(u.cost) DESC,`+fields, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // Read-only cursor.
	items := []UsageGroup{}
	for rows.Next() {
		var item UsageGroup
		var output []any
		switch group {
		case "agent":
			output = []any{&item.AgentID, &item.AgentName}
		case "workspace":
			output = []any{&item.WorkspaceID, &item.WorkspaceName}
		case "user":
			output = []any{&item.UserID, &item.UserName, &item.WorkspaceID, &item.WorkspaceName, &item.AgentID, &item.AgentName}
		}
		if err := rows.Scan(append(output, item.destinations()...)...); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (r *Repository) UsageOptions(ctx context.Context, f UsageFilter) (UsageOptions, error) {
	var out UsageOptions
	where, args := reportWhere(f)
	for _, item := range []struct {
		id, name, joins string
		dest            *[]UsageOption
	}{
		{`u.tenant_id`, `MAX(` + usageWorkspaceName + `)`, usageNamesJoin, &out.Workspaces},
		{`u.agent_id`, usageGroupAgentName, usageAgentJoin, &out.Agents},
		{`u.actor_id`, `MAX(` + usageUserName + `)`, usageNamesJoin, &out.Users},
		{`u.model`, `u.model`, "", &out.Models},
	} {
		rows, err := r.db.QueryContext(ctx, `SELECT `+item.id+`,`+item.name+usageFrom+item.joins+where+` GROUP BY 1 ORDER BY 2,1`, args...)
		if err != nil {
			return out, err
		}
		options, err := scanUsageOptions(rows)
		if err != nil {
			return out, err
		}
		*item.dest = options
	}
	return out, nil
}

func scanUsageOptions(rows *sql.Rows) ([]UsageOption, error) {
	defer rows.Close() //nolint:errcheck // Read-only cursor.
	out := []UsageOption{}
	for rows.Next() {
		var option UsageOption
		if err := rows.Scan(&option.ID, &option.Name); err != nil {
			return nil, err
		}
		out = append(out, option)
	}
	return out, rows.Err()
}
