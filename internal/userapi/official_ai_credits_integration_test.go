//go:build integration

package userapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/aicredit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/secretbox"
)

func TestOfficialAICreditEventsRequireOptIn(t *testing.T) {
	db := testdb.Open(t)
	const workspaceID = 940115
	ids := testdb.IDGen(t, db, "oa_ai_usage", "oa_ai_model_access")
	credits := aicredit.NewRepository(db, ids)
	config, err := credits.Config(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	testdb.Exec(t, db, `UPDATE oa_credit_config SET enabled=0 WHERE id=-1`)
	t.Cleanup(func() {
		testdb.Exec(t, db, `UPDATE oa_credit_config SET enabled=? WHERE id=-1`, config.Enabled)
		testdb.Exec(t, db, `DELETE FROM oa_ai_usage WHERE tenant_id=?`, workspaceID)
		testdb.Exec(t, db, `DELETE FROM oa_ai_model_access WHERE tenant_id=?`, workspaceID)
	})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"正文\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer upstream.Close()
	client := oaedit.NewClient(upstream.URL, "test-key", "test-model", upstream.Client())
	box, err := secretbox.New(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	models := oaedit.NewModelRepository(db, ids, box, upstream.URL, nil, "")
	service := aicredit.NewService(credits, models)
	request := oaedit.Request{Operation: "write", Instruction: "写正文"}
	for i, item := range []struct {
		accept string
		optIn  bool
		text   string
	}{
		{"text/event-stream", false, "delta"}, {"text/event-stream", true, "delta"},
		{"application/x-ndjson", false, "paragraph"}, {"application/x-ndjson", true, "paragraph"},
	} {
		run, err := service.Prepare(t.Context(), aicredit.RunRequest{Selected: &oaedit.SelectedModel{Client: client, Name: "test-model"},
			WorkspaceID: workspaceID, ActorID: 1, AppID: "test-app", Key: fmt.Sprintf("925e9412-ff6a-46f5-9595-%012d", i), Request: request})
		if err != nil {
			t.Fatal(err)
		}
		response := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(response)
		c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/ai", nil)
		c.Request.Header.Set("Accept", item.accept)
		if item.optIn {
			c.Request.Header.Set("X-AI-Credits", "1")
		}
		prompts, _ := testAIPrompts(t.Context())
		streamOfficialAI(c, oaedit.NewAgentWithPrompts(run, prompts), request, nil, time.Minute, run)
		var actual []string
		for line := range strings.SplitSeq(response.Body.String(), "\n") {
			if line == "" {
				continue
			}
			var event oaedit.Event
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event); err != nil {
				t.Fatalf("decode %q: %v", line, err)
			}
			if event.Credit != nil && (event.Credit.Status != "disabled" || event.Credit.Enabled || event.Credit.Points != nil) {
				t.Fatalf("disabled credit state: %+v", *event.Credit)
			}
			actual = append(actual, event.Type)
		}
		want := []string{"stage", item.text, "done"}
		if item.optIn {
			want = []string{"credit_estimate", "stage", item.text, "credit_result", "done"}
		}
		if !slices.Equal(actual, want) {
			t.Fatalf("accept=%s opt-in=%t: got %v want %v", item.accept, item.optIn, actual, want)
		}
	}
}
