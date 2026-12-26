package mpdev_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"github.com/DATA-DOG/go-sqlmock"
)

func TestProjectsShareSource(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	m.ExpectQuery("SELECT .*template_project_source").WillReturnRows(sqlmock.NewRows(strings.Fields("key id name visibility count tid tenant sources")).
		AddRow(1, 1, "a", 2, 0, 10, "A", `["wx1","wx2"]`).
		AddRow(1, 1, "a", 2, 0, 11, "B", `["wx1","wx2"]`).
		AddRow(2, 2, "b", 1, 0, nil, nil, `["wx1"]`))
	projects, err := mpdev.NewTemplateProjectRepository(db, nil).List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(projects) != 2 || len(projects[0].Tenants) != 2 || !slices.Equal(projects[0].SourceAppIDs, []string{"wx1", "wx2"}) || !slices.Equal(projects[1].SourceAppIDs, []string{"wx1"}) {
		t.Fatalf("projects=%+v", projects)
	}
	if !projects[0].VisibleTo(10) || projects[0].VisibleTo(7) || !projects[1].VisibleTo(7) {
		t.Fatal("project visibility mismatch")
	}
}

func TestProjectSourceReplacement(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	repo := mpdev.NewTemplateProjectRepository(db, idgen.New(cache.NewLocal(), 1, 1))
	for _, tc := range []struct {
		input []string
		saved string
	}{
		{[]string{" wx1 ", "wx1", " "}, `["wx1"]`},
		{nil, `["wx1"]`},
		{[]string{}, `[]`},
	} {
		m.ExpectBegin()
		m.ExpectQuery("SELECT id FROM template_project").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
		m.ExpectExec("UPDATE template_project").WillReturnResult(sqlmock.NewResult(0, 1))
		m.ExpectExec("DELETE FROM template_project_tenant").WillReturnResult(sqlmock.NewResult(0, 0))
		if tc.input != nil {
			m.ExpectExec("DELETE FROM template_project_source").WithArgs(1).WillReturnResult(sqlmock.NewResult(0, 1))
			if len(tc.input) > 0 {
				m.ExpectExec("INSERT INTO template_project_source").WithArgs(1, 1, "wx1").WillReturnResult(sqlmock.NewResult(1, 1))
			}
		}
		m.ExpectCommit()
		m.ExpectQuery("SELECT .*template_project_source").WillReturnRows(sqlmock.NewRows(strings.Fields("key id name visibility count tid tenant sources")).AddRow(1, 1, "a", 1, 0, nil, nil, tc.saved))
		p, err := repo.SaveScope(t.Context(), 1, 1, nil, tc.input)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(p.SourceAppIDs)
		if string(raw) != tc.saved {
			t.Fatalf("sources=%s want %s", raw, tc.saved)
		}
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
