//go:build integration

package aicredit

import (
	"errors"
	"sync"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func TestWorkspaceCreditsReserveAndSettle(t *testing.T) {
	ctx := t.Context()
	db := testdb.Open(t)
	ids := testdb.IDGen(t, db, "oa_credit_wallet", "oa_credit_entry", "oa_ai_usage")
	repo := NewRepository(db, ids)
	const workspaceID, otherID = 940101, 940102
	t.Cleanup(func() {
		testdb.Exec(t, db, "DELETE FROM oa_credit_entry WHERE tenant_id IN (?,?)", workspaceID, otherID)
		testdb.Exec(t, db, "DELETE FROM oa_credit_wallet WHERE tenant_id IN (?,?)", workspaceID, otherID)
		testdb.Exec(t, db, "DELETE FROM oa_ai_usage WHERE tenant_id IN (?,?)", workspaceID, otherID)
	})

	grant := Adjustment{WorkspaceID: workspaceID, ActorID: 5, RequestKey: "grant-fixture", Points: 10, Reason: "试用额度"}
	if _, err := repo.Adjust(ctx, grant); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Adjust(ctx, grant); err != nil {
		t.Fatalf("idempotent grant: %v", err)
	}
	grant.Points++
	if _, err := repo.Adjust(ctx, grant); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("changed adjustment: %v", err)
	}

	start := BeginInput{WorkspaceID: workspaceID, ActorID: 3, AppID: "wx-a", ModelID: 11, ModelName: "写作模型",
		Operation: "continue", Fingerprint: "content-fingerprint", PointValue: "0.01", Markup: "1.5", Budget: 6, Deadline: time.Now().Add(time.Minute)}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	idsOfRuns := make(chan int64, 2)
	for _, key := range []string{"run-a", "run-b"} {
		wg.Go(func() {
			input := start
			input.RequestKey = key
			item, err := repo.Begin(ctx, input)
			if err == nil {
				idsOfRuns <- item.ID
			}
			errs <- err
		})
	}
	wg.Wait()
	winner, loser := <-errs, <-errs
	if winner != nil {
		winner, loser = loser, winner
	}
	if winner != nil || !errors.Is(loser, ErrInsufficient) {
		t.Fatalf("concurrent reserve: %v, %v", winner, loser)
	}
	runID := <-idsOfRuns
	balance, err := repo.Balance(ctx, workspaceID)
	if err != nil || balance != (Balance{Available: 4, Frozen: 6}) {
		t.Fatalf("reserved wallet: %+v, %v", balance, err)
	}
	if other, err := repo.Balance(ctx, otherID); err != nil || other != (Balance{}) {
		t.Fatalf("other wallet: %+v, %v", other, err)
	}
	stage := Stage{Operation: "continue", StartedAt: time.Now(), Quote: oaedit.PriceQuote{
		VersionID: 7, PriceRates: oaedit.PriceRates{InputMissCost: "2", InputHitCost: "0.5", OutputCost: "8"},
	}}
	if _, err := repo.Stage(ctx, workspaceID, runID, stage); err != nil {
		t.Fatal(err)
	}
	reportID, err := repo.startUsage(ctx, usageCall{workspaceID: workspaceID, actorID: 3, creditID: runID, appID: "wx-a", runKey: "first-round",
		operation: "continue", round: 1, started: stage.StartedAt, deadline: start.Deadline, model: "writing"})
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SaveUsage(ctx, workspaceID, runID, 0, oaedit.UsageResult{
		Started: true, Usage: &oaedit.TokenUsage{InputMiss: 100_000},
	}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Stage(ctx, workspaceID, runID, stage); err != nil {
		t.Fatal(err)
	}
	if err := repo.Finish(ctx, workspaceID, runID); err != nil {
		t.Fatal(err)
	}
	entry, err := repo.Entry(ctx, workspaceID, runID)
	if err != nil || entry.State != Pending {
		t.Fatalf("provider usage requires review: %+v, %v", entry, err)
	}
	usage := oaedit.TokenUsage{InputMiss: 6000, Output: 1000}
	if err := repo.Reconcile(ctx, workspaceID, runID, 5, "补录缺失用量", []StageUsage{{Index: 1, Usage: usage}}); !errors.Is(err, ErrInput) {
		t.Fatalf("missing usage must not be billed during reconciliation: %v", err)
	}
	if err := repo.Reconcile(ctx, workspaceID, runID, 5, "供应商用量凭证", []StageUsage{{Index: 0, Usage: usage}}); err != nil {
		t.Fatal(err)
	}
	var source, cost string
	if err := db.QueryRow(`SELECT source,cost FROM oa_ai_usage WHERE id=?`, reportID).Scan(&source, &cost); err != nil || source != "reconciled" || cost != "0.02000000000000" {
		t.Fatalf("reconciled usage: source=%s cost=%s err=%v", source, cost, err)
	}
	balance, err = repo.Balance(ctx, workspaceID)
	if err != nil || balance != (Balance{Available: 7, Charged: 3}) {
		t.Fatalf("settled wallet: %+v, %v", balance, err)
	}

	start.RequestKey = "expired-fixture"
	stale, err := repo.Begin(ctx, start)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Stage(ctx, workspaceID, stale.ID, stage); err != nil {
		t.Fatal(err)
	}
	testdb.Exec(t, db, "UPDATE oa_credit_entry SET deadline_at=? WHERE id=?", time.Now().Unix()-1, stale.ID)
	if err := repo.Expire(ctx, workspaceID); err != nil {
		t.Fatal(err)
	}
	entry, err = repo.Entry(ctx, workspaceID, stale.ID)
	if err != nil || entry.State != Released {
		t.Fatalf("expired without final usage: %+v, %v", entry, err)
	}
	balance, err = repo.Balance(ctx, workspaceID)
	if err != nil || balance != (Balance{Available: 7, Charged: 3}) {
		t.Fatalf("released wallet: %+v, %v", balance, err)
	}
}
