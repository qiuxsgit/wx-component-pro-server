//go:build integration

package oaedit

import (
	"crypto/sha256"
	"errors"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func TestImageModelSelectionAndReconnect(t *testing.T) {
	db := testdb.Open(t)
	ctx := t.Context()
	box, err := secretbox.New(strings.Repeat("02", 32))
	if err != nil {
		t.Fatal(err)
	}
	const base = "http://127.0.0.1:42672"
	repo := NewModelRepository(db, testdb.IDGen(t, db, "oa_ai_provider", "oa_model", "oa_model_price"), box, base, nil, "")
	input := ProviderInput{Name: "image-only", BaseURL: base, Protocol: openAIProtocol, APIKey: "secret"}
	p, err := repo.SaveProvider(ctx, 0, input)
	if err != nil {
		t.Fatal(err)
	}
	previous, err := repo.ImageModelID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testdb.Exec(t, db, "UPDATE oa_model_selection SET model_id=? WHERE id=?", previous, imageModelSlot)
		testdb.Exec(t, db, "DELETE FROM oa_model_price WHERE model_id IN (SELECT id FROM oa_model WHERE provider_id=?)", p.ID)
		testdb.Exec(t, db, "DELETE FROM oa_model WHERE provider_id=?", p.ID)
		testdb.Exec(t, db, "DELETE FROM oa_ai_provider WHERE id=?", p.ID)
	})
	in := ModelBillingInput{ProviderID: p.ID, Model: "custom-image", Markup: "1"}
	model, err := repo.SaveModelBilling(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	_, err = repo.SavePrice(ctx, 0, PriceInput{ModelID: model.ID, EffectiveAt: time.Now().Add(-time.Minute), Enabled: true, Meter: ImageCount, PriceRates: PriceRates{OutputImageCost: "1"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SaveImageModel(ctx, &model.ID); err == nil {
		t.Fatal("selected model with disabled adapter")
	}
	adapter := "toapis"
	in.ImageAdapter = &adapter
	if _, err := repo.SaveModelBilling(ctx, in); err != nil {
		t.Fatal(err)
	}
	in.ImageAdapter = nil
	in.Markup = "2"
	if _, err := repo.SaveModelBilling(ctx, in); err != nil {
		t.Fatal(err)
	}
	if err := repo.SaveImageModel(ctx, &model.ID); err != nil {
		t.Fatal(err)
	}
	m, err := repo.ImageModel(ctx)
	if err != nil || m.Adapter != "toapis" || m.Key != "secret" {
		t.Fatalf("selection failed %v", err)
	}
	if err := repo.SaveImageModel(ctx, nil); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(m.Key))
	m.Key = ""
	if original, err := repo.ReconnectImage(ctx, m, digest[:]); err != nil || original.Key != "secret" || original.Adapter != "toapis" {
		t.Fatalf("reconnect after disabling %v", err)
	}
	changed := m
	changed.BaseURL += "/other"
	if _, err := repo.ReconnectImage(ctx, changed, digest[:]); !errors.Is(err, ErrImageConnectionChanged) {
		t.Fatalf("reused new URL %v", err)
	}
	input.APIKey = "rotated"
	if _, err := repo.SaveProvider(ctx, p.ID, input); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ReconnectImage(ctx, m, digest[:]); !errors.Is(err, ErrImageConnectionChanged) {
		t.Fatalf("reused rotated key %v", err)
	}
}
