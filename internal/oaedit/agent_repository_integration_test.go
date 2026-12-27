//go:build integration

package oaedit

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/sqlscript"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func TestAgentSchemaMigration(t *testing.T) {
	db := testdb.Open(t)
	var schema string
	if err := db.QueryRow(`SELECT DATABASE()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	statements := agentMigrationStatements(t)
	if _, err := sqlscript.Execute(t.Context(), db, schema, statements, io.Discard); err != nil {
		t.Fatalf("replay Agent migration: %v", err)
	}
	var roles int
	if err := db.QueryRow(`SELECT COUNT(*) FROM oa_ai_role WHERE id IN (-1,-2,-3,-4,-5)`).Scan(&roles); err != nil || roles != 5 {
		t.Fatalf("expected five provisioned roles: count=%d err=%v", roles, err)
	}
	var personas int
	if err := db.QueryRow(`SELECT COUNT(*) FROM oa_prompt WHERE kind='persona' AND content IS NOT NULL`).Scan(&personas); err != nil || personas == 0 {
		t.Fatalf("expected seeded persona content: count=%d err=%v", personas, err)
	}
}

func agentMigrationStatements(t *testing.T) []sqlscript.Statement {
	t.Helper()
	archives, err := filepath.Glob("../../sqls/release/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range append([]string{"../../sqls/develop/develop.sql"}, archives...) {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		_, body, ok := strings.Cut(string(data), "-- Role-based AI agents.")
		if !ok {
			continue
		}
		section, _, ok := strings.Cut("-- Role-based AI agents."+body, "COMMIT;")
		if !ok {
			t.Fatalf("missing Agent migration commit in %s", path)
		}
		statements, err := sqlscript.Split([]byte(section + "COMMIT;"))
		if err != nil {
			t.Fatal(err)
		}
		return statements
	}
	t.Fatal("missing Agent migration")
	return nil
}

func TestAgentLifecycle(t *testing.T) {
	db := testdb.Open(t)
	ctx := t.Context()
	box, err := secretbox.New(strings.Repeat("01", 32))
	if err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(upstream.Close)
	ids := testdb.IDGen(t, db, "oa_ai_agent", "oa_ai_provider", "oa_prompt", "oa_prompt_version", "oa_model")
	models := NewModelRepository(db, ids, box, upstream.URL, nil, "")
	repo := NewAgentRepository(models)
	resetTestRoles(t, db)
	var wasBillingEnabled bool
	if err := db.QueryRow(`SELECT enabled FROM oa_credit_config WHERE id=-1`).Scan(&wasBillingEnabled); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testdb.Exec(t, db, `UPDATE oa_credit_config SET enabled=? WHERE id=-1`, wasBillingEnabled) })
	testdb.Exec(t, db, `UPDATE oa_credit_config SET enabled=0 WHERE id=-1`)
	p, err := models.SaveProvider(ctx, 0, ProviderInput{Name: "测试提供商", BaseURL: upstream.URL + "/v1", Protocol: openAIProtocol, APIKey: "test-key"})
	if err != nil {
		t.Fatal(err)
	}
	asset, err := repo.SaveAsset(ctx, 0, "persona", "测试人设", "初始人设")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testdb.Exec(t, db, `UPDATE oa_ai_role SET active_agent_id=NULL`)
		testdb.Exec(t, db, `DELETE FROM oa_model WHERE provider_id=?`, p.ID)
		testdb.Exec(t, db, `DELETE FROM oa_ai_agent WHERE provider_id=?`, p.ID)
		testdb.Exec(t, db, `DELETE FROM oa_ai_provider WHERE id=?`, p.ID)
		testdb.Exec(t, db, `DELETE FROM oa_prompt WHERE id=?`, asset.ID)
	})
	if _, err := models.SaveModelBilling(ctx, ModelBillingInput{ProviderID: p.ID, Model: "model1", Markup: "1"}); err != nil {
		t.Fatalf("saving a model without limits: %v", err)
	}
	makeAgent := func(name, role string, skills ...string) AgentSummary {
		t.Helper()
		item, err := repo.Save(ctx, 0, AgentInput{Name: name, Role: role, ProviderID: p.ID, Model: "model1", PersonaID: asset.ID, WorkID: -31, SkillIDs: skills})
		if err != nil || item.Enabled {
			t.Fatalf("new Agent = %+v, %v", item, err)
		}
		return item
	}
	first := makeAgent("标准版", "write", "-51")
	if err := repo.DeleteAsset(ctx, -121, "TOOL"); !errors.Is(err, ErrAssetInput) {
		t.Fatalf("noncanonical deletion: %v", err)
	}
	if err := ValidateStoredPrompts(ctx, db); err != nil {
		t.Fatal(err)
	}
	testdb.Exec(t, db, "UPDATE oa_prompt SET content=REPEAT('x',16000) WHERE id=?", asset.ID)
	if e := ValidateStoredPrompts(ctx, db); !errors.Is(e, ErrPromptTooLong) || !strings.Contains(e.Error(), first.Name) {
		t.Fatalf("upgrade check: %v", e)
	}
	testdb.Exec(t, db, "UPDATE oa_prompt SET content='初始人设' WHERE id=?", asset.ID)
	second := makeAgent("精简版", "write", "-51")
	chat := makeAgent("对话测试", "chat", "-55")
	if _, err := repo.SetActive(ctx, chat.ID, true, nil); err != nil {
		t.Fatal(err)
	}
	if runtime, err := repo.Resolve(ctx, -5); err != nil || runtime.AgentID != chat.ID || runtime.Prompts.Skills["chat"] == "" {
		t.Fatalf("chat role: %d, %v", runtime.AgentID, err)
	}
	if _, err := repo.SetActive(ctx, chat.ID, false, &chat.ID); err != nil {
		t.Fatal(err)
	}
	format := makeAgent("排版", "format", "-52")
	if _, err := repo.SetActive(ctx, format.ID, true, nil); err != nil {
		t.Fatal(err)
	}
	type result struct {
		id  int64
		err error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for _, id := range []int64{first.ID, second.ID} {
		go func() {
			<-start
			_, err := repo.SetActive(ctx, id, true, nil)
			results <- result{id, err}
		}()
	}
	close(start)
	winner, loser := <-results, <-results
	if winner.err != nil {
		winner, loser = loser, winner
	}
	if winner.err != nil || !errors.Is(loser.err, ErrAgentChanged) {
		t.Fatalf("concurrent enable: winner=%+v loser=%+v", winner, loser)
	}
	if _, err := repo.SetActive(ctx, loser.id, true, &winner.id); err != nil {
		t.Fatal(err)
	}
	if err := repo.Delete(ctx, loser.id); !errors.Is(err, ErrAgentInUse) {
		t.Fatalf("delete active = %v", err)
	}
	if err := models.DeleteProvider(ctx, p.ID); !errors.Is(err, ErrAIReferenced) {
		t.Fatalf("delete referenced provider = %v", err)
	}
	if err := repo.DeleteAsset(ctx, asset.ID, "persona"); !errors.Is(err, ErrAIReferenced) {
		t.Fatalf("delete referenced asset = %v", err)
	}
	before, err := repo.Resolve(ctx, OfficialEditor)
	if err != nil || before.AgentID != loser.id || before.Prompts.Persona != "初始人设" {
		t.Fatalf("write snapshot = %+v (%v)", before, err)
	}
	if _, err := repo.SaveAsset(ctx, asset.ID, "persona", asset.Name, "新的人设"); err != nil {
		t.Fatal(err)
	}
	after, err := repo.Resolve(ctx, -2)
	if err != nil || after.AgentID != format.ID || after.Prompts.Persona != "新的人设" || before.Prompts.Persona != "初始人设" {
		t.Fatalf("format snapshot = %+v (%v), old=%q", after, err, before.Prompts.Persona)
	}
	if _, err := repo.SetActive(ctx, loser.id, false, &loser.id); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Resolve(ctx, OfficialEditor); !errors.Is(err, ErrAgentInactive) {
		t.Fatalf("disabled write = %v", err)
	}
	if _, err := repo.Resolve(ctx, -2); err != nil {
		t.Fatalf("format role affected by write change: %v", err)
	}
	if err := repo.Delete(ctx, loser.id); err != nil {
		t.Fatalf("delete stopped Agent: %v", err)
	}

	// 公共片段会随种子升级。按本库写作快照找出四项等长技能能容纳的最大长度，
	// 保证当前人设能启用，扩展人设后才超限。
	const skillCount = 4
	snapshot := before.Prompts
	skillSize := sort.Search(4000, func(i int) bool {
		body := strings.Repeat("字", i+1)
		snapshot.Skills = map[string]string{"write": strings.Repeat(body+"\n\n", skillCount-1) + body}
		return errors.Is(validateAgentLength(snapshot, "write"), ErrPromptTooLong)
	})
	var skillIDs []string
	for i := 0; i < skillCount; i++ {
		skill, err := repo.SaveAsset(ctx, 0, "skill", "长技能"+strconv.Itoa(i), strings.Repeat("字", skillSize))
		if err != nil {
			t.Fatal(err)
		}
		skillIDs = append(skillIDs, strconv.FormatInt(skill.ID, 10))
		t.Cleanup(func() { testdb.Exec(t, db, `DELETE FROM oa_prompt WHERE id=?`, skill.ID) })
	}
	if _, err := repo.Save(ctx, 0, AgentInput{Name: "过长配置", Role: "write", ProviderID: p.ID, Model: "model1", PersonaID: asset.ID, WorkID: -31, SkillIDs: append(skillIDs, "-51", "-52", "-53")}); !errors.Is(err, ErrPromptTooLong) {
		t.Fatalf("save oversized configuration = %v", err)
	}
	longAgent := makeAgent("长度校验", "write", skillIDs...)
	race := make(chan error, 2)
	start = make(chan struct{})
	go func() {
		<-start
		_, err := repo.SetActive(ctx, longAgent.ID, true, nil)
		race <- err
	}()
	go func() {
		<-start
		_, err := repo.SaveAsset(ctx, asset.ID, "persona", asset.Name, strings.Repeat("字", 1000))
		race <- err
	}()
	close(start)
	firstErr, secondErr := <-race, <-race
	if firstErr != nil {
		firstErr, secondErr = secondErr, firstErr
	}
	if firstErr != nil || !errors.Is(secondErr, ErrPromptTooLong) {
		t.Fatalf("concurrent asset save and enable = %v, %v", firstErr, secondErr)
	}

	billing, err := models.SaveModelBilling(ctx, ModelBillingInput{ProviderID: p.ID, Model: "model1", Markup: "1"})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback() //nolint:errcheck // Release the test lock.
	var lockID int64
	if err := tx.QueryRowContext(ctx, `SELECT id FROM oa_ai_role WHERE id=-1 FOR UPDATE`).Scan(&lockID); err != nil {
		t.Fatal(err)
	}
	priceCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	_, err = models.SavePrice(priceCtx, 0, PriceInput{ModelID: billing.ID, EffectiveAt: time.Now(), Enabled: true,
		PriceRates: PriceRates{InputMissCost: "1", InputHitCost: "0", OutputCost: "2"}})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("price write bypassed AI config lock: %v", err)
	}
}

func TestLegacyEnvironmentImport(t *testing.T) {
	db := testdb.Open(t)
	ctx := t.Context()
	var existing bool
	if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM oa_ai_agent)`).Scan(&existing); err != nil {
		t.Fatal(err)
	}
	if existing {
		t.Skip("environment-only import requires a test fixture without existing Agents")
	}
	resetTestRoles(t, db)
	box, err := secretbox.New(strings.Repeat("10", 32))
	if err != nil {
		t.Fatal(err)
	}
	const endpoint = "http://127.0.0.1:18181/v1/chat/completions"
	models := NewModelRepository(db, testdb.IDGen(t, db, "oa_ai_provider"), box, endpoint, nil, "")
	repo := NewAgentRepository(models)
	importLegacy := func(expect bool) {
		t.Helper()
		if imported, err := repo.ImportLegacy(ctx, endpoint, "imported-model", "import-key"); err != nil || imported != expect {
			t.Fatalf("import: got %v %v, want %v", imported, err, expect)
		}
	}
	importLegacy(true)
	runtime, err := repo.Resolve(ctx, OfficialEditor)
	if err != nil || runtime.UpstreamModel != "imported-model" {
		t.Fatalf("imported runtime = %+v, %v", runtime, err)
	}
	var seeded bool
	if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM oa_prompt WHERE id=-21 AND content IS NOT NULL)`).Scan(&seeded); err != nil {
		t.Fatal(err)
	}
	var personaID int64
	if err := db.QueryRow(`SELECT persona_id FROM oa_ai_agent WHERE id=?`, runtime.AgentID).Scan(&personaID); err != nil ||
		(seeded && personaID != -21) || (!seeded && personaID != -1) {
		t.Fatalf("imported persona = %d (per-role seed present: %v), err=%v", personaID, seeded, err)
	}
	t.Cleanup(func() {
		testdb.Exec(t, db, `DELETE FROM oa_ai_agent WHERE provider_id=?`, runtime.ProviderID)
		testdb.Exec(t, db, `DELETE FROM oa_ai_provider WHERE id=?`, runtime.ProviderID)
	})
	importLegacy(false)
	if _, err := repo.SetActive(ctx, runtime.AgentID, false, &runtime.AgentID); err != nil {
		t.Fatal(err)
	}
	if err := repo.Delete(ctx, runtime.AgentID); err != nil {
		t.Fatal(err)
	}
	importLegacy(false)
	if _, err := repo.Resolve(ctx, OfficialEditor); !errors.Is(err, ErrAgentInactive) {
		t.Fatalf("import re-enabled write role: %v", err)
	}
	if _, err := repo.Resolve(ctx, -2); err != nil {
		t.Fatalf("import did not preserve format Agent: %v", err)
	}
}

func resetTestRoles(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, role := range agentRoles {
		var active *int64
		var seeded bool
		if err := db.QueryRow(`SELECT active_agent_id,legacy_seed_done FROM oa_ai_role WHERE id=?`, role.id).Scan(&active, &seeded); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			testdb.Exec(t, db, `UPDATE oa_ai_role SET active_agent_id=?,legacy_seed_done=? WHERE id=?`, active, seeded, role.id)
		})
	}
	testdb.Exec(t, db, `UPDATE oa_ai_role SET active_agent_id=NULL,legacy_seed_done=0`)
}
