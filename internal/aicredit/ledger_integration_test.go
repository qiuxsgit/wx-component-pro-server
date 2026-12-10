//go:build integration

package aicredit

import (
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func TestWorkspaceLedgerFiltersAndIsolation(t *testing.T) {
	ctx := t.Context()
	db := testdb.Open(t)
	ids := testdb.IDGen(t, db, "oa_credit_entry")
	repo := NewRepository(db, ids)
	const mine, other = int64(942101), int64(942102)
	t.Cleanup(func() {
		testdb.Exec(t, db, "DELETE FROM oa_credit_entry WHERE tenant_id IN (?,?)", mine, other)
	})
	insert := func(tenantID int64, key, kind, operation string, state State, points, balance, timestamp int64) {
		t.Helper()
		id, err := ids.Next(ctx, "oa_credit_entry")
		if err != nil {
			t.Fatal(err)
		}
		testdb.Exec(t, db, `INSERT INTO oa_credit_entry
			(id,tenant_id,actor_id,request_key,kind,operation,state,points,available_after,stages,reason,created_at,updated_at)
			VALUES (?,?,1,?,?,?,?,?,?,JSON_ARRAY(),'内部备注',?,?)`,
			id, tenantID, key, kind, operation, state, points, balance, timestamp-1, timestamp)
	}
	insert(mine, "grant", "adjust", "", Settled, 10, 10, 1001)
	insert(mine, "spend", "run", "draft", Settled, 3, 7, 1002)
	insert(mine, "release", "run", "continue", Released, 0, 7, 1003)
	insert(mine, "reduce", "adjust", "", Settled, -2, 5, 1004)
	insert(mine, "hold", "run", "format", Running, 0, 4, 1005)
	insert(mine, "pending", "run", "draft", Pending, 0, 3, 1006)
	insert(other, "other-grant", "adjust", "", Settled, 99, 99, 1007)

	page, err := repo.ListLedger(ctx, mine, "", LedgerCursor{}, 2)
	if err != nil || page.Total != 4 || len(page.Items) != 2 || page.Next == nil ||
		page.Items[0].Change != -2 || page.Items[0].AvailableAfter != 5 || page.Items[1].Change != 0 || page.Items[1].Operation != "continue" {
		t.Fatalf("all: %+v err=%v", page, err)
	}
	insert(mine, "new-grant", "adjust", "", Settled, 20, 25, 1008)
	page, err = repo.ListLedger(ctx, mine, "", *page.Next, 2)
	if err != nil || page.Total != 5 || len(page.Items) != 2 || page.Next != nil || page.Items[0].Change != -3 || page.Items[1].Change != 10 {
		t.Fatalf("next page: %+v err=%v", page, err)
	}
	for filter, want := range map[string][]int64{"gain": {20, 10}, "spend": {-3}} {
		page, err := repo.ListLedger(ctx, mine, filter, LedgerCursor{}, 20)
		if err != nil || page.Total != int64(len(want)) || len(page.Items) != len(want) {
			t.Fatalf("%s: %+v err=%v", filter, page, err)
		}
		for i, item := range page.Items {
			if item.Change != want[i] {
				t.Fatalf("%s[%d]: %+v", filter, i, item)
			}
		}
	}
}
