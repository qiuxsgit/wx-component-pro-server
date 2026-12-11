//go:build integration

package aicredit_test

import (
	"errors"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/aicredit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func TestSaveCreditConfigPreservesOmittedSwitch(t *testing.T) {
	db := testdb.Open(t)
	repo := aicredit.NewRepository(db, nil)
	ctx := t.Context()
	original, err := repo.Config(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testdb.Exec(t, db, `UPDATE oa_credit_config SET enabled=?,point_value=? WHERE id=-1`, original.Enabled, original.PointValue)
	})
	testdb.Exec(t, db, `UPDATE oa_credit_config SET enabled=1,point_value=0.01 WHERE id=-1`)

	if _, _, err := repo.SaveConfig(ctx, "0", nil); !errors.Is(err, aicredit.ErrAmount) {
		t.Fatalf("invalid point value error = %v", err)
	}
	before, after, err := repo.SaveConfig(ctx, "0.02", nil)
	if err != nil || !before.Enabled || before.PointValue != "0.01000000" || !after.Enabled {
		t.Fatalf("legacy save before=%+v after=%+v err=%v", before, after, err)
	}
	disabled := false
	before, after, err = repo.SaveConfig(ctx, "0.03", &disabled)
	if err != nil || !before.Enabled || after.Enabled {
		t.Fatalf("disable before=%+v after=%+v err=%v", before, after, err)
	}
	current, err := repo.Config(ctx)
	if err != nil || current.Enabled || current.PointValue != "0.03000000" {
		t.Fatalf("saved config=%+v err=%v", current, err)
	}
}

func TestEnableCreditChecksActiveAgentPrice(t *testing.T) {
	db := testdb.Open(t)
	repo := aicredit.NewRepository(db, nil)
	ctx := t.Context()
	original, err := repo.Config(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const agentID, providerID = 894341, 894342
	var active *int64
	if err := db.QueryRow(`SELECT active_agent_id FROM oa_ai_role WHERE id=-1`).Scan(&active); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testdb.Exec(t, db, `UPDATE oa_ai_role SET active_agent_id=? WHERE id=-1`, active)
		testdb.Exec(t, db, `DELETE FROM oa_ai_agent WHERE id=?`, agentID)
		testdb.Exec(t, db, `UPDATE oa_credit_config SET enabled=?,point_value=? WHERE id=-1`, original.Enabled, original.PointValue)
	})
	testdb.Exec(t, db, `UPDATE oa_credit_config SET enabled=0,point_value=0.01 WHERE id=-1`)
	testdb.Exec(t, db, `INSERT INTO oa_ai_agent (id,role_id,name,provider_id,model,model_name,persona_id,work_id,rule_ids,skill_ids)
		VALUES (?,-1,'测试 Agent',?,'unpriced-test-model','测试模型',0,0,JSON_ARRAY(),JSON_ARRAY())`, agentID, providerID)
	testdb.Exec(t, db, `UPDATE oa_ai_role SET active_agent_id=? WHERE id=-1`, agentID)
	enabled := true
	if _, _, err := repo.SaveConfig(ctx, "0.02", &enabled); !errors.Is(err, oaedit.ErrAgentBilling) {
		t.Fatalf("unpriced agent error = %v", err)
	}
	current, err := repo.Config(ctx)
	if err != nil || current.Enabled || current.PointValue != "0.01000000" {
		t.Fatalf("rejected save changed config=%+v err=%v", current, err)
	}
	testdb.Exec(t, db, `UPDATE oa_ai_role SET active_agent_id=NULL WHERE id=-1`)
	if _, after, err := repo.SaveConfig(ctx, "0.02", &enabled); err != nil || !after.Enabled {
		t.Fatalf("enable after=%+v err=%v", after, err)
	}
}
