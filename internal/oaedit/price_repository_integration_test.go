//go:build integration

package oaedit

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/sqlscript"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/secretbox"
)

func TestPriceRepositoryVersions(t *testing.T) {
	db := testdb.Open(t)
	ids := testdb.IDGen(t, db, "oa_model", "oa_model_price")
	modelID, err := ids.Next(t.Context(), "oa_model")
	if err != nil {
		t.Fatal(err)
	}
	testdb.Exec(t, db, `INSERT INTO oa_model (id,name,model,endpoint,input_cost,output_cost,markup,key_enc,legacy_prices_migrated)
		VALUES (?, '定价测试', 'price-test', 'https://example.com', 0, 0, 1, 'test-only', 1)`, modelID)
	t.Cleanup(func() {
		testdb.Exec(t, db, "DELETE FROM oa_model_price WHERE model_id=?", modelID)
		testdb.Exec(t, db, "DELETE FROM oa_model WHERE id=?", modelID)
	})

	repo := NewModelRepository(db, ids, nil, "", nil, "")
	older := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	rates := PriceRates{InputMissCost: "1.01234567", InputHitCost: "0.12345678", OutputCost: "8"}
	in := PriceInput{ModelID: modelID, EffectiveAt: older, PriceRates: rates, Enabled: true}
	base, err := repo.SavePrice(t.Context(), 0, in)
	if err != nil || base.ID <= 0 {
		t.Fatalf("create: %+v, %v", base, err)
	}
	if _, err = repo.SavePrice(t.Context(), 0, in); !errors.Is(err, ErrPriceConflict) {
		t.Fatalf("duplicate: %v", err)
	}
	in.EffectiveAt = older.Add(30 * time.Minute)
	in.Windows = []PriceWindow{{PriceRates: rates, Weekdays: 127, StartMin: 0, EndMin: 720, Remark: "忙时"}}
	in.Enabled = false
	newer, err := repo.SavePrice(t.Context(), 0, in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = repo.SavePrice(t.Context(), newer.ID, in); err != nil {
		t.Fatalf("identical update: %v", err)
	}
	items, err := repo.ListPrices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(items, func(v PriceVersion) bool { return v.ID == newer.ID })
	if index < 0 {
		t.Fatal("missing version")
	}
	item := items[index]
	if !item.IsCurrent || item.Enabled || item.ActiveWindow != nil || item.InputHitCost != rates.InputHitCost ||
		len(item.Windows) != 1 || item.Windows[0].PriceRates != rates {
		t.Fatalf("unexpected stored version: %+v", item)
	}
	if err = repo.DeletePrice(t.Context(), item.ID); err != nil {
		t.Fatal(err)
	}
	items, err = repo.ListPrices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	index = slices.IndexFunc(items, func(v PriceVersion) bool { return v.ID == base.ID })
	if index < 0 || !items[index].IsCurrent || !items[index].Enabled {
		t.Fatalf("removing current version must fall back to base price: %+v", items)
	}
}

func TestPriceMigrationReplay(t *testing.T) {
	db := testdb.Open(t)
	ids := testdb.IDGen(t, db, "oa_model")
	legacyID, err := ids.Next(t.Context(), "oa_model")
	if err != nil {
		t.Fatal(err)
	}
	testdb.Exec(t, db, `INSERT INTO oa_model (id,name,model,endpoint,input_cost,output_cost,markup,key_enc)
		VALUES (?, '旧配置', 'legacy-pricing', 'https://example.com', 0, '3.12345678', 1, 'test-only')`, legacyID)
	t.Cleanup(func() {
		testdb.Exec(t, db, "DELETE FROM oa_model_price WHERE model_id=?", legacyID)
		testdb.Exec(t, db, "DELETE FROM oa_model WHERE id=?", legacyID)
	})
	box, err := secretbox.New(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	const localEndpoint = "http://127.0.0.1:42672"
	repo := NewModelRepository(db, ids, box, localEndpoint, nil, "")
	item, err := repo.Create(t.Context(), ModelSettingsInput{
		Name: "新配置", Model: "new-pricing", Endpoint: localEndpoint, Markup: "1", APIKey: "test-only",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testdb.Exec(t, db, "DELETE FROM oa_model_price WHERE model_id=?", item.ID)
		testdb.Exec(t, db, "DELETE FROM oa_model WHERE id=?", item.ID)
	})
	var database string
	if err = db.QueryRow("SELECT DATABASE()").Scan(&database); err != nil {
		t.Fatal(err)
	}
	statements := priceMigrationStatements(t)
	replay := func() {
		t.Helper()
		summary, err := sqlscript.Execute(t.Context(), db, database, statements, io.Discard)
		if err != nil || summary.Ignored != 1 {
			t.Fatalf("replay price migration: %+v, %v", summary, err)
		}
	}
	replay()
	var rates PriceRates
	if err = db.QueryRow(`SELECT input_miss_cost, input_hit_cost, output_cost FROM oa_model_price WHERE id=?`, -legacyID).
		Scan(&rates.InputMissCost, &rates.InputHitCost, &rates.OutputCost); err != nil ||
		rates != (PriceRates{InputMissCost: "0.00000000", InputHitCost: "0.00000000", OutputCost: "3.12345678"}) {
		t.Fatalf("migrated rates: %+v, %v", rates, err)
	}
	rates.InputHitCost = "0.01"
	if _, err = repo.SavePrice(t.Context(), -legacyID, PriceInput{
		ModelID: legacyID, EffectiveAt: time.Unix(946684800, 0), PriceRates: rates, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	replay()
	var cachedCost string
	if err = db.QueryRow("SELECT input_hit_cost FROM oa_model_price WHERE id=?", -legacyID).Scan(&cachedCost); err != nil || cachedCost != "0.01000000" {
		t.Fatalf("edited cache cost after replay: %q, %v", cachedCost, err)
	}
	if err = repo.DeletePrice(t.Context(), -legacyID); err != nil {
		t.Fatal(err)
	}
	replay()
	var count int
	if err = db.QueryRow("SELECT COUNT(*) FROM oa_model_price WHERE model_id IN (?,?)", legacyID, item.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("replay created unexpected price versions: %d, %v", count, err)
	}
}

func priceMigrationStatements(t *testing.T) []sqlscript.Statement {
	t.Helper()
	root := os.DirFS("../..")
	archives, err := fs.Glob(root, "sqls/release/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range append([]string{"sqls/develop/develop.sql"}, archives...) {
		body, err := fs.ReadFile(root, path)
		if err != nil {
			t.Fatal(err)
		}
		start := strings.Index(string(body), "-- 公众号 AI 模型定价版本。")
		if start < 0 {
			continue
		}
		section, _, found := strings.Cut(string(body[start:]), "COMMIT;")
		if !found {
			t.Fatalf("missing price migration commit in %s", path)
		}
		statements, err := sqlscript.Split([]byte(section + "COMMIT;"))
		if err != nil {
			t.Fatal(err)
		}
		return statements
	}
	t.Fatal("missing price migration")
	return nil
}
