//go:build integration

package oaedit

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/secretbox"
)

func TestModelRepositoryRuntimeSelection(t *testing.T) {
	db := testdb.Open(t)
	box, err := secretbox.New(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	type call struct{ model, key string }
	calls := make(chan call, 3)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var in struct {
			Model string `json:"model"`
		}
		if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
			t.Error(err)
		}
		calls <- call{in.Model, req.Header.Get("Authorization")}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()
	legacy := NewClient(upstream.URL, "legacy-key", "legacy-model", upstream.Client())
	repo := NewModelRepository(db, testdb.IDGen(t, db, "oa_model"), box, upstream.URL, legacy, "legacy-model")
	var initial *int64
	if err := db.QueryRow("SELECT model_id FROM oa_model_selection WHERE id = -1").Scan(&initial); err != nil {
		t.Fatal(err)
	}
	var added []int64
	const anotherRole AgentRole = -902101
	t.Cleanup(func() {
		testdb.Exec(t, db, "DELETE FROM oa_model_selection WHERE id = ?", anotherRole)
		testdb.Exec(t, db, "UPDATE oa_model_selection SET model_id = ? WHERE id = -1", initial)
		for _, id := range added {
			testdb.Exec(t, db, "DELETE FROM oa_model WHERE id = ?", id)
		}
	})
	testdb.Exec(t, db, "UPDATE oa_model_selection SET model_id = NULL WHERE id = -1")
	first, err := repo.Current(t.Context())
	if err != nil || first != legacy {
		t.Fatalf("legacy fallback: %v", err)
	}
	in := ModelSettingsInput{Name: "测试模型甲", Endpoint: upstream.URL + "/chat", Model: "model-a", APIKey: "write-only-a", Markup: "1.51234567"}
	create := func(in ModelSettingsInput) ModelSettings {
		t.Helper()
		item, err := repo.Create(t.Context(), in)
		if err != nil {
			t.Fatal(err)
		}
		added = append(added, item.ID)
		return item
	}
	a := create(in)
	in.Name, in.Model, in.APIKey, in.Markup = "测试模型乙", "model-b", "write-only-b", "2.125"
	b := create(in)
	if err := repo.Activate(t.Context(), a.ID); err != nil {
		t.Fatal(err)
	}
	if err := repo.BindModel(t.Context(), anotherRole, a.ID); err != nil {
		t.Fatal(err)
	}
	modelA, err := repo.Current(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Activate(t.Context(), b.ID); err != nil {
		t.Fatal(err)
	}

	in.APIKey = ""
	if _, err := repo.Save(t.Context(), b.ID, in); err != nil {
		t.Fatal(err)
	}
	in.Endpoint = upstream.URL + "/changed"
	if _, err := repo.Save(t.Context(), b.ID, in); !errors.Is(err, ErrModelKeyRequired) {
		t.Fatalf("changed endpoint: %v", err)
	}

	modelB, err := repo.Current(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	otherModel, err := repo.ModelForAgent(t.Context(), anotherRole)
	if err != nil {
		t.Fatal(err)
	}
	for _, model := range []Model{modelA, modelB, otherModel} {
		if err := model.Stream(t.Context(), "system", "user", func(ModelDelta) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	if one, two, three := <-calls, <-calls, <-calls; one != (call{"model-a", "Bearer write-only-a"}) || two != (call{"model-b", "Bearer write-only-b"}) || three != one {
		t.Fatalf("unexpected model selections: %+v %+v %+v", one, two, three)
	}
	list, err := repo.List(t.Context())
	if err != nil || list.ActiveID == nil || *list.ActiveID != b.ID {
		t.Fatalf("model list: %+v %v", list, err)
	}
	data, err := json.Marshal(list)
	if err != nil || strings.Contains(string(data), "write-only") || !strings.Contains(string(data), `"markup":"1.51234567"`) {
		t.Fatalf("model list did not preserve precision or mask credentials: %s", data)
	}
	var saved string
	if err := db.QueryRow("SELECT key_enc FROM oa_model WHERE id=?", b.ID).Scan(&saved); err != nil || saved == "" || strings.Contains(saved, "write-only") {
		t.Fatal("credential not encrypted")
	}
}
