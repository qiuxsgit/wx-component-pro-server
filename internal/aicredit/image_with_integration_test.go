//go:build integration

package aicredit

import (
	"database/sql"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func TestBeginImageWithWritesImageDataInSameTransaction(t *testing.T) {
	ctx := t.Context()
	db := testdb.Open(t)
	ids := testdb.IDGen(t, db, "oa_credit_wallet", "oa_credit_entry")
	repo := NewRepository(db, ids)
	service := NewService(repo, nil)
	const workspaceID = 972301
	t.Cleanup(func() {
		testdb.Exec(t, db, "DELETE FROM oa_credit_entry WHERE tenant_id=?", workspaceID)
		testdb.Exec(t, db, "DELETE FROM oa_credit_wallet WHERE tenant_id=?", workspaceID)
	})
	if _, err := repo.Adjust(ctx, Adjustment{WorkspaceID: workspaceID, ActorID: 1, RequestKey: "image-with-grant", Points: 10, Reason: "test"}); err != nil {
		t.Fatal(err)
	}
	in := ImageBegin{BeginInput: BeginInput{
		WorkspaceID: workspaceID, ActorID: 1, AppID: "wx-image-with", ModelID: 1,
		ModelName: "image", Operation: "generate_image", RequestKey: "image-with",
		Fingerprint: "fingerprint", PointValue: "1", Markup: "1", Budget: 3,
		Deadline: time.Now().Add(time.Minute),
	}, Spec: oaedit.ImageSpec{Width: 1024, Height: 1024}, ConfirmedPoints: 3}
	var called bool
	entry, err := service.BeginImageWith(ctx, in, func(tx *sql.Tx, got Entry) error {
		called = true
		var count int
		return tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM oa_credit_entry WHERE id=?", got.ID).Scan(&count)
	})
	if err != nil {
		t.Fatal(err)
	}
	if !called || entry.ID == 0 {
		t.Fatalf("entry=%+v called=%v", entry, called)
	}
}
