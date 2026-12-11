//go:build integration

package oaedit

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/secretbox"
)

func TestNamedConfigurationVersionsAndPatches(t *testing.T) {
	db := testdb.Open(t)
	ctx := t.Context()
	box, err := secretbox.New(strings.Repeat("02", 32))
	if err != nil {
		t.Fatal(err)
	}
	models := NewModelRepository(db, testdb.IDGen(t, db, "oa_ai_agent", "oa_ai_provider", "oa_prompt", "oa_prompt_version", "oa_model"), box, "", nil, "")
	repo := NewAgentRepository(models)
	name := "Task2 版本资源"
	otherName := "Task2 同名资源"
	created, err := repo.UpsertAssetByName(ctx, "rule", AssetPatch{NamePresent: true, Name: name, ContentPresent: true, Content: "第一版\r\n内容"}, nil)
	if err != nil || created.Version != 1 || created.Asset.Content != "第一版\n内容" {
		t.Fatalf("create named asset = %+v, %v", created, err)
	}
	if _, err := repo.UpsertAssetByName(ctx, "rule", AssetPatch{NamePresent: true, Name: name, ContentPresent: true, Content: "过期"}, intPtr(0)); !errors.Is(err, ErrPromptConflict) {
		t.Fatalf("stale create = %v", err)
	}
	updated, err := repo.UpsertAssetByName(ctx, "rule", AssetPatch{NamePresent: true, Name: name}, intPtr(1))
	if err != nil || updated.Version != 2 || updated.Asset.Content != created.Asset.Content {
		t.Fatalf("omitted content update = %+v, %v", updated, err)
	}
	if _, err := repo.UpsertAssetByName(ctx, "rule", AssetPatch{NamePresent: true, Name: name, ContentPresent: true, Content: ""}, intPtr(2)); !errors.Is(err, ErrAssetInput) {
		t.Fatalf("empty content = %v", err)
	}
	other, err := repo.UpsertAssetByName(ctx, "persona", AssetPatch{NamePresent: true, Name: otherName, ContentPresent: true, Content: "独立类型"}, nil)
	if err != nil || other.Asset.Kind != "persona" {
		t.Fatalf("same name in another kind = %+v, %v", other, err)
	}
	if err := repo.DeleteAssetByName(ctx, "rule", name, 1); !errors.Is(err, ErrPromptConflict) {
		t.Fatalf("stale delete = %v", err)
	}
	if err := repo.DeleteAssetByName(ctx, "rule", name, 2); err != nil {
		t.Fatalf("unreferenced delete = %v", err)
	}
	if _, err := repo.UpsertAssetByName(ctx, "rule", AssetPatch{NamePresent: true, Name: name, ContentPresent: true, Content: "重建"}, intPtr(2)); err != nil {
		t.Fatalf("explicit recreation = %v", err)
	}
}

func TestNamedAgentPartialMergeAndActivation(t *testing.T) {
	db := testdb.Open(t)
	ctx := t.Context()
	box, err := secretbox.New(strings.Repeat("03", 32))
	if err != nil {
		t.Fatal(err)
	}
	var unavailable atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if unavailable.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"model1","display_name":"Model One"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer upstream.Close()
	models := NewModelRepository(db, testdb.IDGen(t, db, "oa_ai_agent", "oa_ai_provider", "oa_prompt", "oa_prompt_version", "oa_model"), box, upstream.URL, nil, "")
	repo := NewAgentRepository(models)
	provider, err := models.SaveProvider(ctx, 0, ProviderInput{Name: "Task2 Agent Provider", BaseURL: upstream.URL + "/v1", Protocol: openAIProtocol, APIKey: "key"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = models.SaveModelBilling(ctx, ModelBillingInput{ProviderID: provider.ID, Model: "model1", Markup: "1", Limits: BillingLimits{InputLimit: 1000, OutputLimit: 1000, OutputField: "max_tokens"}})
	if err != nil {
		t.Fatal(err)
	}
	assets := make(map[string]AgentAsset)
	for _, asset := range []struct{ kind, name, body string }{
		{"persona", "Task2 Agent Persona", "人设"},
		{"work", "Task2 Agent Work", "工作"},
		{"rule", "Task2 Agent Rule A", "规则甲"},
		{"rule", "Task2 Agent Rule B", "规则乙"},
		{"skill", "Task2 Agent Skill", "技能"},
	} {
		item, err := repo.SaveAsset(ctx, 0, asset.kind, asset.name, asset.body)
		if err != nil {
			t.Fatal(err)
		}
		assets[asset.name] = item
	}
	t.Cleanup(func() {
		testdb.Exec(t, db, `UPDATE oa_ai_role SET active_agent_id=NULL WHERE id=-1`)
		testdb.Exec(t, db, `DELETE FROM oa_ai_agent WHERE name LIKE 'Task2 Agent%'`)
		testdb.Exec(t, db, `DELETE FROM oa_model WHERE provider_id=?`, provider.ID)
		testdb.Exec(t, db, `DELETE FROM oa_ai_provider WHERE id=?`, provider.ID)
		for _, item := range assets {
			testdb.Exec(t, db, `DELETE FROM oa_prompt_version WHERE prompt_id=?`, item.ID)
			testdb.Exec(t, db, `DELETE FROM oa_prompt WHERE id=?`, item.ID)
		}
	})
	first, err := repo.UpsertAgentByName(ctx, AgentPatch{
		NamePresent: true, Name: "Task2 Agent One", RolePresent: true, Role: "write",
		ProviderNamePresent: true, ProviderName: provider.Name, ModelPresent: true, Model: "model1",
		PersonaNamePresent: true, PersonaName: "Task2 Agent Persona", WorkNamePresent: true, WorkName: "Task2 Agent Work",
		RuleNamesPresent: true, RuleNames: []string{"Task2 Agent Rule B", "Task2 Agent Rule A"}, SkillNamesPresent: true, SkillNames: []string{"Task2 Agent Skill"},
	}, nil)
	if err != nil || first.Version != 1 || first.Enabled || !reflect.DeepEqual(first.RuleIDs, []string{strconv.FormatInt(assets["Task2 Agent Rule B"].ID, 10), strconv.FormatInt(assets["Task2 Agent Rule A"].ID, 10)}) {
		t.Fatalf("create Agent = %+v, %v", first, err)
	}
	updated, err := repo.UpsertAgentByName(ctx, AgentPatch{NamePresent: true, Name: first.Name, WorkNamePresent: true, WorkName: "Task2 Agent Work", ExpectedActiveIDPresent: false}, intPtr(first.Version))
	if err != nil || updated.Version != first.Version+1 || updated.RuleIDs == nil {
		t.Fatalf("partial Agent update = %+v, %v", updated, err)
	}
	unavailable.Store(true)
	unchangedPair, err := repo.UpsertAgentByName(ctx, AgentPatch{NamePresent: true, Name: first.Name, ProviderNamePresent: true, ProviderName: provider.Name, ModelPresent: true, Model: "model1", WorkNamePresent: true, WorkName: "Task2 Agent Work"}, intPtr(updated.Version))
	if err != nil || unchangedPair.Version != updated.Version+1 {
		t.Fatalf("same provider/model prompt update after catalog outage = %+v, %v", unchangedPair, err)
	}
	if _, err := repo.UpsertAgentByName(ctx, AgentPatch{NamePresent: true, Name: first.Name, RuleNamesPresent: true, RuleNames: []string{}, ExpectedActiveIDPresent: false}, intPtr(unchangedPair.Version)); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.UpsertAgentByName(ctx, AgentPatch{NamePresent: true, Name: first.Name, EnabledPresent: true, Enabled: true}, intPtr(unchangedPair.Version+1)); !errors.Is(err, ErrAgentInput) {
		t.Fatalf("missing expected active id = %v", err)
	}
	activeID := first.ID
	enabled, err := repo.UpsertAgentByName(ctx, AgentPatch{NamePresent: true, Name: first.Name, EnabledPresent: true, Enabled: true, ExpectedActiveIDPresent: true, ExpectedActiveID: &activeID}, intPtr(unchangedPair.Version+2))
	if err != nil || !enabled.Enabled {
		t.Fatalf("enable Agent = %+v, %v", enabled, err)
	}
}

func intPtr(value int64) *int { converted := int(value); return &converted }
