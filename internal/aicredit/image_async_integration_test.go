//go:build integration

package aicredit

import (
	"errors"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func TestAsyncImageClaimSurvivesExpiry(t *testing.T) {
	ctx := t.Context()
	db := testdb.Open(t)
	repo := NewRepository(db, testdb.IDGen(t, db, "oa_credit_entry", "oa_credit_wallet"))
	svc := NewService(repo, nil)
	const workspace = 932144
	t.Cleanup(func() {
		testdb.Exec(t, db, "DELETE FROM oa_credit_entry WHERE tenant_id=?", workspace)
		testdb.Exec(t, db, "DELETE FROM oa_credit_wallet WHERE tenant_id=?", workspace)
	})
	if _, err := repo.Adjust(ctx, Adjustment{WorkspaceID: workspace, ActorID: 6, RequestKey: "grant", Points: 60, Reason: "test"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	in := BeginInput{WorkspaceID: workspace, ActorID: 6, RequestKey: "async", Fingerprint: "a", AppID: "wx_a", ModelID: 3,
		Operation: "generate_cover", Budget: 30, PointValue: "0.01", Markup: "1", Deadline: now.Add(time.Minute),
		Stage: &Stage{StartedAt: now, ImageSpec: &oaedit.ImageSpec{Width: 640, Height: 480},
			PriceVersion: &oaedit.PriceVersion{ID: 1, PriceInput: oaedit.PriceInput{Enabled: true, Meter: oaedit.ImageCount, PriceRates: oaedit.PriceRates{OutputImageCost: "0.30"}}}}}
	entry, err := repo.Begin(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if err = svc.ClaimAsyncImage(ctx, workspace, entry.ID); err != nil {
		t.Fatal(err)
	}
	if err = svc.ClaimAsyncImage(ctx, workspace, entry.ID); !errors.Is(err, ErrAlreadyStarted) {
		t.Fatalf("duplicate submission = %v", err)
	}
	in.RequestKey = "abandoned"
	if _, err = repo.Begin(ctx, in); err != nil {
		t.Fatal(err)
	}
	testdb.Exec(t, db, "UPDATE oa_credit_entry SET deadline_at=1 WHERE tenant_id=?", workspace)
	if err = repo.Expire(ctx, workspace); err != nil {
		t.Fatal(err)
	}
	if balance, err := repo.Balance(ctx, workspace); err != nil || balance != (Balance{Available: 30, Frozen: 30}) {
		t.Fatalf("after expiry = %+v, %v", balance, err)
	}
	for range 2 {
		if err = svc.FinishImage(ctx, ImageFinish{WorkspaceID: workspace, EntryID: entry.ID, Disposition: ImageCharge, Usage: &oaedit.ImageUsage{OutputImages: 1}}); err != nil {
			t.Fatal(err)
		}
	}
	if balance, err := repo.Balance(ctx, workspace); err != nil || balance != (Balance{Available: 30, Charged: 30}) {
		t.Fatalf("after settlement = %+v, %v", balance, err)
	}
}
