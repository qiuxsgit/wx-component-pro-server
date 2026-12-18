//go:build integration

package aicredit

import (
	"database/sql"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/secretbox"
)

func TestBeginImageWithWritesImageDataInSameTransaction(t *testing.T) {
	ctx := t.Context()
	db := testdb.Open(t)
	ids := testdb.IDGen(t, db, "oa_credit_wallet", "oa_credit_entry", "oa_model", "oa_model_price")
	repo := NewRepository(db, ids)
	config, err := repo.Config(ctx)
	if err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	const endpoint = "http://127.0.0.1:42672/v1"
	models := oaedit.NewModelRepository(db, ids, box, endpoint, nil, "")
	model, err := models.Create(ctx, oaedit.ModelSettingsInput{Name: "图片事务测试", Model: "image-with", Endpoint: endpoint, Markup: "1", APIKey: "test-only"})
	if err != nil {
		t.Fatal(err)
	}
	service := NewService(repo, models)
	const workspaceID = 972301
	t.Cleanup(func() {
		testdb.Exec(t, db, "UPDATE oa_credit_config SET enabled=?,point_value=? WHERE id=-1", config.Enabled, config.PointValue)
		testdb.Exec(t, db, "DELETE FROM oa_model_price WHERE model_id=?", model.ID)
		testdb.Exec(t, db, "DELETE FROM oa_model WHERE id=?", model.ID)
		testdb.Exec(t, db, "DELETE FROM oa_credit_entry WHERE tenant_id=?", workspaceID)
		testdb.Exec(t, db, "DELETE FROM oa_credit_wallet WHERE tenant_id=?", workspaceID)
	})
	testdb.Exec(t, db, "UPDATE oa_credit_config SET enabled=1,point_value=0.01 WHERE id=-1")
	_, err = models.SavePrice(ctx, 0, oaedit.PriceInput{ModelID: model.ID, EffectiveAt: time.Now().Add(-time.Minute),
		Enabled: true, Meter: oaedit.ImageCount, PriceRates: oaedit.PriceRates{OutputImageCost: "0.03"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Adjust(ctx, Adjustment{WorkspaceID: workspaceID, ActorID: 1, RequestKey: "image-with-grant", Points: 10, Reason: "test"}); err != nil {
		t.Fatal(err)
	}
	in := ImageBegin{BeginInput: BeginInput{
		WorkspaceID: workspaceID, ActorID: 1, AppID: "wx-image-with", ModelID: model.ID,
		ModelName: model.Name, Operation: "generate_image", RequestKey: "image-with",
		Fingerprint: "fingerprint",
		Deadline:    time.Now().Add(time.Minute),
	}, Spec: oaedit.ImageSpec{Width: 1024, Height: 1024}, ConfirmedPoints: 3}
	var visibleID int64
	entry, err := service.BeginImageWith(ctx, in, func(tx *sql.Tx, got Entry) error {
		return tx.QueryRowContext(ctx, "SELECT id FROM oa_credit_entry WHERE id=?", got.ID).Scan(&visibleID)
	})
	if err != nil {
		t.Fatal(err)
	}
	if visibleID == 0 || visibleID != entry.ID || entry.Held != in.ConfirmedPoints {
		t.Fatalf("entry=%+v visibleID=%d", entry, visibleID)
	}
}
