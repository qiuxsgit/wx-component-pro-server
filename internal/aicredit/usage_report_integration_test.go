//go:build integration

package aicredit_test

import (
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/aicredit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func TestUsageReportGroupsAndBeijingDays(t *testing.T) {
	db := testdb.Open(t)
	repo := aicredit.NewRepository(db, nil)
	const workspace, other, user, user2, agent, agent2, credit = 894351, 894352, 894353, 894354, 894355, 894356, 894357
	const model = "usage-report-test-model"
	start := time.Date(2026, 12, 9, 16, 0, 0, 0, time.UTC)
	t.Cleanup(func() {
		testdb.Exec(t, db, `DELETE FROM oa_ai_usage WHERE model=?`, model)
		testdb.Exec(t, db, `DELETE FROM oa_credit_entry WHERE id=?`, credit)
		testdb.Exec(t, db, `DELETE FROM account WHERE id IN (?,?)`, user, user2)
		testdb.Exec(t, db, `DELETE FROM tenant WHERE id IN (?,?)`, workspace, other)
	})
	testdb.Exec(t, db, `INSERT INTO account (id,phone,nickname,created_at,updated_at) VALUES
		(?, '13912345678', '', NOW(), NOW()), (?, '13987654321', '账单测试', NOW(), NOW())`, user, user2)
	testdb.Exec(t, db, `INSERT INTO tenant (id,name,owner_account_id,created_at,updated_at) VALUES
		(?, '甲工作空间', ?, NOW(), NOW()), (?, '乙工作空间', ?, NOW(), NOW())`, workspace, user, other, user2)
	testdb.Exec(t, db, `INSERT INTO oa_credit_entry (id,tenant_id,actor_id,request_key,kind,state,points,available_after,stages,created_at,updated_at)
		VALUES (?, ?, ?, 'usage-credit-test', 'run', 'settled', 3, 0, JSON_ARRAY(),?,?)`, credit, workspace, user, start.Unix(), start.Unix())
	seed := func(id, workspaceID, userID, agentID int64, name, key string, round int, started time.Time,
		creditID, cost, input, output, cache, images any, source string, finished bool) {
		t.Helper()
		var end any
		if finished {
			end = started.Add(time.Minute).UnixMilli()
		}
		testdb.Exec(t, db, `INSERT INTO oa_ai_usage (id,tenant_id,actor_id,appid,run_key,round_no,operation,credit_id,
			agent_id,agent_name,provider_name,model,started_at,deadline_at,finished_at,source,cost,input_tokens,output_tokens,cache_hit_tokens,output_images,quote)
			VALUES (?,?,?,'wx-test',?,?,'compose',?, ?,?,'供应商',?, ?,?,?,?,?,?,?,?,?,JSON_OBJECT('version_id','12'))`,
			id, workspaceID, userID, key, round, creditID, agentID, name, model, started.UnixMilli(), started.Add(time.Minute).UnixMilli(),
			end, source, cost, input, output, cache, images)
	}
	seed(894361, workspace, user, agent, "写作旧名", "outside-range", 1, start.Add(-time.Millisecond), nil, "9", 2, 2, 0, nil, "official", true)
	seed(894362, workspace, user, agent, "写作旧名", "usage-credit-test", 1, start, credit, "0.01000000000001", 10, 2, 0, nil, "official", true)
	seed(894363, workspace, user, agent, "写作旧名", "usage-credit-test", 2, start, credit, "0.02000000000002", nil, 8, nil, nil, "estimated", true)
	seed(894364, other, user, agent, "写作旧名", "other-space", 1, start, nil, "0.03000000000003", 20, 3, 5, nil, "official", true)
	seed(894365, workspace, user, agent2, "排版旧名", "other-agent", 1, start, nil, "0.04000000000004", 40, 12, 6, nil, "official", true)
	seed(894366, other, user2, 0, "", "image", 1, start, nil, "0.05000000000005", nil, nil, nil, 1, "official", true)
	seed(894367, other, user2, agent, "写作旧名", "interrupted", 1, start.Add(24*time.Hour), nil, nil, nil, nil, nil, nil, "unknown", false)
	testdb.Exec(t, db, `UPDATE oa_ai_usage SET deadline_at=? WHERE id=894367`, time.Now().Add(-time.Minute).UnixMilli())

	ctx := t.Context()
	f := aicredit.UsageFilter{From: start, Until: start.Add(72 * time.Hour), Model: model}
	analysis, err := repo.AnalyzeUsage(ctx, f, "agent")
	if err != nil {
		t.Fatal(err)
	}
	if analysis.Summary.Calls != 6 || analysis.Summary.UnknownCount != 1 || analysis.Summary.ChargedPoints != "3" ||
		analysis.Summary.Cost == nil || *analysis.Summary.Cost != "0.15000000000015" || analysis.Summary.EstimatedCost != "0.02000000000002" {
		t.Fatalf("summary = %+v", analysis.Summary)
	}
	days := analysis.Days
	if len(days) != 3 || days[0].Date != "2026-12-10" || days[0].Calls != 5 || days[1].Cost != nil || days[1].UnknownCount != 1 ||
		days[2].Calls != 0 || days[2].Cost == nil || *days[2].Cost != "0" {
		t.Fatalf("days = %+v", days)
	}
	groups := analysis.Groups
	if len(groups) != 3 || groups[0].AgentID == nil || *groups[0].AgentID != agent || groups[0].Calls != 4 ||
		groups[0].InputCount != 2 || groups[0].OutputCount != 3 || groups[0].CacheHitCount != 2 {
		t.Fatalf("agent groups = %+v", groups)
	}
	userAnalysis, err := repo.AnalyzeUsage(ctx, f, "user")
	if err != nil || len(userAnalysis.Groups) != 5 {
		t.Fatalf("user groups = %+v, err = %v", userAnalysis.Groups, err)
	}
	first := userAnalysis.Groups[0]
	if first.UserName == "" || first.WorkspaceName == "" || first.AgentName == "" {
		t.Fatalf("user group identities = %+v", first)
	}
	f.Limit, f.Offset = 2, 1
	items, total, err := repo.ListUsage(ctx, f)
	if err != nil || total != 6 || len(items) != 2 || items[0].ID != 894366 || items[1].ID != 894365 || items[1].UserName != "139****5678" {
		t.Fatalf("page total=%d items=%+v err=%v", total, items, err)
	}
	row, err := repo.UsageDetail(ctx, 894367)
	if err != nil || row.State != "interrupted" || row.ChargedPoints != nil {
		t.Fatalf("expired call=%+v err=%v", row, err)
	}
	testdb.Exec(t, db, `UPDATE oa_ai_usage SET credit_id=? WHERE id=894367`, credit)
	row, err = repo.UsageDetail(ctx, 894367)
	if err != nil || row.State != "interrupted" || row.ChargedPoints == nil || *row.ChargedPoints != "3" {
		t.Fatalf("expired round of settled run=%+v err=%v", row, err)
	}
	row, err = repo.UsageDetail(ctx, 894362)
	if err != nil || row.State != "settled" || row.ChargedPoints == nil || *row.ChargedPoints != "3" ||
		row.CacheHitTokens == nil || *row.CacheHitTokens != "0" {
		t.Fatalf("settled call=%+v err=%v", row, err)
	}
	options, err := repo.UsageOptions(ctx, f)
	if err != nil || len(options.Agents) != 3 || len(options.Users) != 2 || len(options.Models) != 1 || options.Models[0].ID != model {
		t.Fatalf("options=%+v err=%v", options, err)
	}
}
