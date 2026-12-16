//go:build integration

package officialmenu

import (
	"context"
	"errors"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/officialcontent"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
	"net/http"
	"testing"
)

func TestMenuWorkspaceConcurrent(t *testing.T) {
	db := testdb.Open(t)
	ids := testdb.IDGen(t, db, "official_menu_workspace", "official_menu_pending")
	q := Scope{TenantID: 56, AppID: "wxMenuConcurrencyIntegration"}
	t.Cleanup(func() {
		testdb.Exec(t, db, "DELETE FROM official_menu_pending WHERE appid=?", q.AppID)
		testdb.Exec(t, db, "DELETE FROM official_menu_workspace WHERE appid=?", q.AppID)
	})
	ctx := t.Context()
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		// Separate caches force the SQL path to handle both initializers.
		s := New(db, ids, officialcontent.New(officialcontent.Deps{Cache: cache.NewLocal()}))
		go func(q Scope) {
			<-start
			_, err := s.Save(ctx, q, Draft{Name: "默认", Kind: KindDefault})
			results <- err
		}(q)
	}
	close(start)
	a, b := <-results, <-results
	if a != nil {
		a, b = b, a
	}
	if a != nil || !errors.Is(b, ErrConflict) {
		t.Fatalf("save conflicts %v, %v", a, b)
	}

	s, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/cgi-bin/menu/get" {
			t.Errorf("unexpected request: %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"menu":{"button":[{"name":"入口","type":"click","key":"home"}]}}`))
	})
	s.store = repository{db, ids}
	st, err := s.Drafts(ctx, q)
	if err != nil || len(st.Drafts) != 1 {
		t.Fatal(st, err)
	}
	id, err := ids.Next(context.Background(), "official_menu_pending")
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.store.update(ctx, q, func(st *State) error {
		st.Pending = &Pending{ID: id, Action: "publish", Draft: &st.Drafts[0]}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	owner := q
	q.TenantID++
	st, err = s.Drafts(ctx, q)
	if err != nil || st.Pending == nil || !st.Pending.Transferred || st.Pending.Draft != nil || st.Pending.ID != id || st.Drafts == nil || len(st.Drafts) != 0 {
		t.Fatal(st, err)
	}
	if _, err = s.Save(ctx, q, Draft{Name: "新空间", Kind: KindDefault}); err != nil {
		t.Fatal(err)
	}
	st, err = s.Drafts(ctx, owner)
	if err != nil || st.Pending == nil || st.Pending.Draft == nil || st.Pending.Draft.Name != "默认" {
		t.Fatal(st, err)
	}
	live, err := s.Live(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	op := Operation{PendingID: id, Action: "clear", Revision: live.Revision}
	if _, err = s.Remove(ctx, q, op); !errors.Is(err, ErrPending) {
		t.Fatal(err)
	}
	op.Action = "cleanup"
	if _, err = s.Resolve(ctx, q, op); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	op.Action = "release"
	st, err = s.Resolve(ctx, q, op)
	if err != nil || st.Pending != nil {
		t.Fatal(st, err)
	}
	st, err = s.Drafts(ctx, owner)
	if err != nil || st.Pending != nil || len(st.Drafts) != 1 {
		t.Fatal(st, err)
	}
}
