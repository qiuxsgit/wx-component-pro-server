package officialcontent

import (
	"errors"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func platformDraftFixture(t *testing.T) (*Service, Scope) {
	t.Helper()
	db := testdb.Open(t)
	ids := testdb.IDGen(t, db, "official_platform_draft", "official_draft_push", "official_draft_push_link", "official_publish_job")
	scope := Scope{TenantID: 631409, AppID: "wx-platform-test"}
	service := New(Deps{Jobs: NewRepository(db, ids)})
	t.Cleanup(func() {
		testdb.Exec(t, db, "DELETE FROM official_publish_job WHERE tenant_id=?", scope.TenantID)
		testdb.Exec(t, db, "DELETE FROM official_draft_push WHERE tenant_id=?", scope.TenantID)
		testdb.Exec(t, db, "DELETE FROM official_draft_push_link WHERE tenant_id=?", scope.TenantID)
		testdb.Exec(t, db, "DELETE FROM official_platform_draft WHERE tenant_id=?", scope.TenantID)
	})
	return service, scope
}

func TestPlatformDraftIncompleteRoundTrip(t *testing.T) {
	s, scope := platformDraftFixture(t)
	ctx := t.Context()
	draft, err := s.CreatePlatformDraft(ctx, scope, []PlatformArticle{{Content: "<h2>产品要点</h2><p>等选封面</p>"}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.GetPlatformDraft(ctx, scope, draft.ID)
	if err != nil || got.Articles[0].Title != "" || got.Articles[0].Content != "<h2>产品要点</h2><p>等选封面</p>" ||
		got.Articles[0].ID == "" || got.Revision != draft.Revision {
		t.Fatalf("got %+v, %v", got, err)
	}
	list, total, err := s.ListPlatformDrafts(ctx, scope, 0, 20)
	if err != nil || total != 1 || len(list) != 1 || list[0].ID != draft.ID || list[0].Articles[0].Content != "" {
		t.Fatalf("list: %+v, %d, %v", list, total, err)
	}
}

func TestPlatformDraftScopeAndRevision(t *testing.T) {
	s, scope := platformDraftFixture(t)
	ctx := t.Context()
	draft, err := s.CreatePlatformDraft(ctx, scope, []PlatformArticle{{Title: "原文"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetPlatformDraft(ctx, Scope{TenantID: scope.TenantID + 1, AppID: scope.AppID}, draft.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign workspace read: %v", err)
	}
	same, err := s.UpdatePlatformDraft(ctx, scope, draft.ID, draft.Revision, draft.Articles)
	if err != nil || same.Revision != draft.Revision {
		t.Fatalf("same revision: %+v, %v", same, err)
	}
	draft.Articles[0].Title = "已改"
	updated, err := s.UpdatePlatformDraft(ctx, scope, draft.ID, draft.Revision, draft.Articles)
	if err != nil || updated.Revision == draft.Revision {
		t.Fatalf("updated: %+v, %v", updated, err)
	}
	if _, err := s.UpdatePlatformDraft(ctx, scope, draft.ID, draft.Revision, draft.Articles); !errors.Is(err, ErrRevision) {
		t.Fatalf("stale revision: %v", err)
	}
}

func TestPlatformDraftCopySelection(t *testing.T) {
	s, scope := platformDraftFixture(t)
	ctx := t.Context()
	source, err := s.CreatePlatformDraft(ctx, scope, []PlatformArticle{{Title: "一"}, {Title: "二"}, {Title: "三"}})
	if err != nil {
		t.Fatal(err)
	}
	result, err := s.CopyPlatformDraft(ctx, scope, source.ID, []string{source.Articles[2].ID, source.Articles[0].ID})
	if err != nil || len(result.Articles) != 2 || result.Articles[0].Title != "一" || result.Articles[1].Title != "三" ||
		result.ID == source.ID || result.Articles[0].ID == source.Articles[0].ID || result.Locked || result.PushedRevision != "" {
		t.Fatalf("copy: %+v, %v", result, err)
	}
	if _, err := s.CopyPlatformDraft(ctx, scope, source.ID, nil); err == nil {
		t.Fatal("empty selection accepted")
	}
}

func TestPlatformDraftHTMLKeepsStableAssets(t *testing.T) {
	got := sanitizePlatformContent(`<p onclick="boom()" style="text-align: center">正常<img data-draft-asset="42" src="https://files.example/signed/secret" alt="图"></p><script>boom()</script>`)
	for _, want := range []string{`text-align: center`, `data-draft-asset="42"`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
	for _, denied := range []string{"onclick", "script", "secret", "/signed/"} {
		if strings.Contains(got, denied) {
			t.Errorf("unsafe %q in %q", denied, got)
		}
	}
}

func TestPlatformLayoutStyles(t *testing.T) {
	got := sanitizePlatformContent(`<p style="border-left: 3px solid rgb(12, 78, 31); padding: 12px; background-color: #effaf7; font-family: serif; border: url(bad); position: fixed"><u><span style="color: #ab3020">周五</span></u></p>`)
	want := `<p style="border-left: 3px solid rgb(12, 78, 31); padding: 12px; background-color: #effaf7; font-family: serif"><u><span style="color: #ab3020">周五</span></u></p>`
	if got != want {
		t.Fatalf("got %s", got)
	}
}
