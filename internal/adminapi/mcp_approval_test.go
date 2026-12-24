package adminapi_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mcp"
	"github.com/DATA-DOG/go-sqlmock"
)

func TestPlatformApprovalRechecksSnapshotAndConsumesOnce(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // SQL mock.
	mc := cache.NewLocal()
	const id = "0123456789abcdef0123456789abcdef"
	item := mcp.Approval{ID: id, OwnerID: 1, TokenID: "87", Tool: "refresh_component_token", Version: 3, ExpiresAt: time.Now().Add(time.Minute),
		Params: json.RawMessage(`{"reason":"test"}`)}
	raw, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	if err := mc.Set(t.Context(), "wxcp:mcp:approval:1:"+id, string(raw), time.Minute); err != nil {
		t.Fatal(err)
	}
	sink := &auditSink{}
	router := newTestRouter(t, testEnv{initialized: true, loggedIn: true, mcpTokens: testMCPTokenStore{}, approvalCache: mc, approvalDB: db, auditSink: sink})
	path := "/api/admin/v1/platform/mcp-tokens/confirmations/" + id
	expect := func(version string) {
		mock.ExpectQuery("SELECT t.ver FROM mcp_tokens .*JOIN mcp_function_grant").WithArgs("platform", item.Tool, item.TokenID, item.OwnerID, sqlmock.AnyArg()).WillReturnRows(sqlmock.NewRows([]string{"ver"}).AddRow(3))
		mock.ExpectQuery("SELECT .* FROM system_config s LEFT JOIN component_secret").WillReturnRows(sqlmock.NewRows([]string{"component_appid", "updated_at"}).AddRow("wxapp", version))
	}
	expect("v1")
	w := doAuthed(router, "GET", path, "")
	var result struct {
		Data struct {
			Revision string `json:"revision"`
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.Data.Revision == "" || len(sink.got) > 0 {
		t.Fatalf("preview: %s", w.Body)
	}
	post := fmt.Sprintf(`{"revision":%q}`, result.Data.Revision)
	expect("v2")
	if w := doAuthed(router, "POST", path, post); !strings.Contains(w.Body.String(), `"code":409`) || len(sink.got) > 0 {
		t.Fatalf("stale: %s", w.Body)
	}
	expect("v1")
	if w := doAuthed(router, "POST", path, post); !strings.Contains(w.Body.String(), `"code":200`) || len(sink.got) != 1 {
		t.Fatalf("confirm: %s", w.Body)
	}
	if w := doAuthed(router, "POST", path, post); !strings.Contains(w.Body.String(), `"code":409`) || len(sink.got) != 1 {
		t.Fatalf("replay: %s", w.Body)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
