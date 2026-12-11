//go:build integration

package oaedit

import (
	"errors"
	"strings"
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

func intPtr(value int) *int { return &value }
