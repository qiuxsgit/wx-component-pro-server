//go:build integration

package mpdev_test

import (
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func TestTemplateImportConcurrentReservationAndBinding(t *testing.T) {
	db := testdb.Open(t)
	r := mpdev.NewTemplateProjectRepository(db, testdb.IDGen(t, db, "template_project", "template_import", "template_project_assignment"))
	ctx := t.Context()
	project, err := r.Create(ctx, "concurrent-import-test", mpdev.TemplatePrivate, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testdb.Exec(t, db, "DELETE FROM template_import WHERE project_id=?", project.ID)
		testdb.Exec(t, db, "DELETE FROM template_project_assignment WHERE project_id=?", project.ID)
		testdb.Exec(t, db, "DELETE FROM template_project WHERE id=?", project.ID)
	})

	type reservation struct {
		item    mpdev.TemplateImport
		created bool
		err     error
	}
	results := make(chan reservation, 2)
	start := make(chan struct{})
	for range 2 {
		go func() {
			<-start
			item, created, err := r.BeginImport(ctx, mpdev.TemplateImport{
				DraftID: 66100, DraftCreatedAt: 123, TemplateType: 1, ProjectID: project.ID,
				Version: "1.1.0", Baseline: []int64{1, 2},
			})
			results <- reservation{item: item, created: created, err: err}
		}()
	}
	close(start)
	first, second := <-results, <-results
	if first.err != nil || second.err != nil || first.item.ID != second.item.ID || first.created == second.created {
		t.Fatalf("expected a single reservation, got %+v and %+v", first, second)
	}

	bindings := make(chan reservation, 2)
	start = make(chan struct{})
	for range 2 {
		go func() {
			<-start
			item, err := r.BindImport(ctx, first.item.ID, 66101, nil)
			bindings <- reservation{item: item, err: err}
		}()
	}
	close(start)
	for range 2 {
		got := <-bindings
		if got.err != nil || got.item.TemplateID == nil || *got.item.TemplateID != 66101 {
			t.Fatalf("concurrent bind: %+v", got)
		}
	}
	stored, err := r.Project(ctx, project.ID)
	if err != nil || stored.TemplateCount != 1 {
		t.Fatalf("expected one version, got %+v, %v", stored, err)
	}
}
