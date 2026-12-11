//go:build integration

package oaedit

import (
	"errors"
	"strconv"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func TestNamedAssetDeletionRejectsReferencedResource(t *testing.T) {
	db := testdb.Open(t)
	ctx := t.Context()
	ids := testdb.IDGen(t, db, "oa_ai_agent", "oa_prompt", "oa_prompt_version")
	repo := NewAgentRepository(NewModelRepository(db, ids, nil, "", nil, ""))
	item, err := repo.UpsertAssetByName(ctx, "rule", AssetPatch{NamePresent: true, Name: "Task2 Referenced Rule", ContentPresent: true, Content: "引用规则"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO oa_ai_agent(id,role_id,name,provider_id,model,model_name,persona_id,work_id,rule_ids,skill_ids,version) VALUES(?,?,?,?,?,?,?,?,?,?,1)`, 9910201, -1, "Task2 Referenced Agent", -9910201, "model", "model", -1, -2, `[]`, `[`+formatID(item.Asset.ID)+`]`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testdb.Exec(t, db, `DELETE FROM oa_ai_agent WHERE id=?`, 9910201)
		testdb.Exec(t, db, `DELETE FROM oa_prompt_version WHERE prompt_id=?`, item.Asset.ID)
		testdb.Exec(t, db, `DELETE FROM oa_prompt WHERE id=?`, item.Asset.ID)
	})
	if err := repo.DeleteAssetByName(ctx, "rule", item.Asset.Name, item.Version); !errors.Is(err, ErrAIReferenced) {
		t.Fatalf("referenced named delete = %v", err)
	}
}

func formatID(id int64) string {
	return strconv.FormatInt(id, 10)
}
