//go:build integration

package oaedit

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func TestPromptRepositoryVersions(t *testing.T) {
	db := testdb.Open(t)
	repo := NewPromptRepository(db, testdb.IDGen(t, db, "oa_prompt", "oa_prompt_version"))
	const operator = 9021208
	var startingID int64
	var startingVersion int
	if err := db.QueryRow("SELECT v.id, v.version FROM oa_prompt p JOIN oa_prompt_version v ON v.id = p.current_version_id WHERE p.id = -5").Scan(&startingID, &startingVersion); err != nil {
		t.Fatal(err)
	}
	var added []int64
	t.Cleanup(func() {
		testdb.Exec(t, db, "UPDATE oa_prompt SET current_version_id = ? WHERE id = -5", startingID)
		testdb.Exec(t, db, "DELETE FROM oa_prompt_version WHERE prompt_id = -5 AND version > ? AND operator_id = ?", startingVersion, operator)
		for _, id := range added {
			testdb.Exec(t, db, "DELETE FROM oa_prompt_version WHERE prompt_id = ?", id)
			testdb.Exec(t, db, "DELETE FROM oa_prompt WHERE id = ?", id)
		}
	})
	before, err := repo.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, body := range []string{"调整衔接方式", "调整续写节奏"} {
		wg.Go(func() {
			_, err := repo.Save(t.Context(), -5, startingVersion, operator, body)
			results <- err
		})
	}
	wg.Wait()
	close(results)
	success, conflicts := 0, 0
	for err := range results {
		switch {
		case err == nil:
			success++
		case errors.Is(err, ErrPromptConflict):
			conflicts++
		default:
			t.Fatal(err)
		}
	}
	if success != 1 || conflicts != 1 {
		t.Fatalf("success=%d conflicts=%d", success, conflicts)
	}
	after, err := repo.Snapshot(t.Context())
	if err != nil || before.Skills["continue"] == after.Skills["continue"] ||
		before.systemPrompt("format") != after.systemPrompt("format") {
		t.Fatalf("unexpected snapshot after edit: %v", err)
	}
	if _, err := repo.Restore(t.Context(), -5, startingVersion+1, operator, -4); !errors.Is(err, ErrPromptNotFound) {
		t.Fatalf("restoring another skill version: %v", err)
	}
	restored, err := repo.Restore(t.Context(), -5, startingVersion+1, operator, startingID)
	if err != nil || restored.Version != startingVersion+2 || restored.Content != before.Skills["continue"] {
		t.Fatalf("restore = %+v, %v", restored, err)
	}
	for _, name := range []string{"规则甲", "规则乙", "规则丙"} {
		rule, err := repo.CreateRule(t.Context(), operator, name, strings.Repeat("字", 4000))
		if err != nil {
			t.Fatal(err)
		}
		added = append(added, rule.ID)
	}
	if _, err := repo.CreateRule(t.Context(), operator, "超长规则", strings.Repeat("字", 4000)); !errors.Is(err, ErrPromptTooLong) {
		t.Fatalf("creating oversized combined prompt: %v", err)
	}
	testdb.Exec(t, db, "UPDATE oa_prompt SET current_version_id = 0 WHERE id = -5")
	if _, err := repo.Snapshot(t.Context()); err == nil {
		t.Fatal("missing skill should fail snapshot loading")
	}
}
