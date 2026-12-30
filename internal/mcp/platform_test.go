package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

var originalGrants = []string{"ai.read", "ai.write", "ai.delete", "pricing.read", "pricing.write", "image.read", "image.write"}

func TestPlatformScopes(t *testing.T) {
	defs := platformTools(nil, nil, nil, nil)
	names := map[string]bool{}
	for _, def := range defs {
		if names[def.name] {
			t.Fatal("duplicate tool", def.name)
		}
		names[def.name] = true
	}
	for _, tc := range []struct {
		grants   []string
		count    int
		includes string
	}{
		{nil, 0, ""}, {[]string{readAI, readPricing, readImage}, 23, "get_image_model"}, {[]string{writeAI, writePricing, writeImage}, 12, "upsert_model_price"}, {[]string{deleteAI}, 4, "delete_ai_rule"}, {originalGrants, 39, "get_ai_tool"},
		{[]string{decryptCallbacks}, 1, "decrypt_callback_event"}, {[]string{readCallbacks}, 2, "get_callback_event_summary"}, {[]string{readTokens}, 1, "list_token_audits"},
		{[]string{writePricing}, 2, "upsert_model_billing"}, {[]string{writeImage}, 1, "set_image_model"}, {[]string{readCustomers, readAuthorizers}, 9, "preview_authorizer_reconcile"},
		{[]string{readCosts}, 8, "get_ai_cost_analysis"}, {[]string{readSystem}, 5, "get_storage_status"}, {[]string{readMCPAudit}, 2, "list_mcp_call_logs"},
		{[]string{readStatus}, 3, "diagnose_platform"}, {[]string{readAgentDiagnostics}, 0, ""}, {[]string{readAgentDiagnostics, readAI}, 27, "preview_ai_agent_prompt"},
	} {
		allowed := []string{}
		for _, d := range defs {
			if d.allowed(tc.grants) {
				allowed = append(allowed, d.name)
			}
		}
		if len(allowed) != tc.count || !strings.Contains(strings.Join(allowed, ","), tc.includes) {
			t.Errorf("grants %v: %v", tc.grants, allowed)
		}
	}
}

func TestPlatformConcurrentAuthorization(t *testing.T) {
	h := NewServer(ToolsDependencies{
		PublicOrigin: func(context.Context) (string, error) { return "https://platform.example", nil },
		Tokens: authFunc(func(_ context.Context, token string) (TokenIdentity, error) {
			return TokenIdentity{Permissions: map[string][]string{"logs": {readTokens}, "callbacks": {readCallbacks}, "decode": {decryptCallbacks}}[token]}, nil
		}),
		descriptions: func(_ context.Context, keys []string) (map[string]string, error) {
			for _, key := range keys {
				if strings.HasPrefix(key, "mcp_list_ai_") {
					t.Errorf("unrelated description loaded %q", key)
				}
			}
			return map[string]string{"mcp_list_token_audits": "审计", "mcp_list_callback_events": "回调", "mcp_get_callback_event_summary": "摘要", "mcp_decrypt_callback_event": "脱敏解码"}, nil
		},
		tools: platformTools(nil, nil, nil, nil),
	})
	var wg sync.WaitGroup
	for _, token := range []string{"logs", "callbacks", "empty", "logs", "callbacks", "decode"} {
		wg.Go(func() {
			rpc := func(body string) string {
				r := httptest.NewRequest("POST", "https://platform.example/mcp", strings.NewReader(body))
				r.Header.Set("Authorization", "Bearer "+token)
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("Accept", "application/json, text/event-stream")
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				return w.Body.String()
			}
			list := rpc(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
			if strings.Contains(list, "decrypt_callback_event") != (token == "decode") {
				t.Errorf("wrong decode permission for %s: %s", token, list)
			}
			if token != "decode" && !strings.Contains(rpc(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"decrypt_callback_event","arguments":{"id":"42"}}}`), "FORBIDDEN") {
				t.Errorf("decode accepted for %s", token)
			}
			if strings.Contains(list, "list_token_audits") != (token == "logs") || strings.Contains(list, "list_callback_events") != (token == "callbacks") || strings.Contains(list, "error") || strings.Contains(list, "get_ai_") {
				t.Errorf("token %s: %s", token, list)
			}
			if token != "logs" && !strings.Contains(rpc(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_token_audits","arguments":{}}}`), "FORBIDDEN") {
				t.Errorf("stale call accepted for %s", token)
			}
		})
	}
	wg.Wait()
}

func TestPlatformDiagnosticProjection(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // SQL mock.
	mock.ExpectQuery("SELECT CAST[(]id AS CHAR[)] AS id,source,authorizer_appid,info_type,msg_type,process_status,received_at FROM callback_event WHERE id=").WithArgs(int64(9007199254740993)).WillReturnRows(sqlmock.NewRows([]string{"id", "source", "authorizer_appid", "info_type", "msg_type", "process_status", "received_at"}).AddRow("9007199254740993", 2, "wx1", "updateauthorized", "", 2, "2026-01-01"))
	for _, d := range platformTools(nil, nil, db, nil) {
		if d.name == "get_callback_event_summary" {
			data, err := d.run(t.Context(), json.RawMessage(`{"id":"9007199254740993"}`), nil)
			if err != nil || !strings.Contains(fmt.Sprint(data), "9007199254740993") {
				t.Fatalf("callback: %v %v", data, err)
			}
		}
		if d.name == "list_callback_events" {
			for _, bad := range []string{`{"limit":999}`, `{"from":"bad"}`, `{"appid":42}`, `{"payload":true}`, `{"from":"2026-12-22T12:00:00Z","until":"2026-12-01T00:00:00Z"}`} {
				if _, err := d.run(t.Context(), json.RawMessage(bad), nil); err != errInvalidArguments {
					t.Fatalf("bad args %s: %v", bad, err)
				}
			}
		}
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestPromptPreviewFromReadOnlyConfiguration(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // SQL mock.
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT a.id,a.role_id.*WHERE a.id=").WithArgs(int64(4)).WillReturnRows(
		sqlmock.NewRows(strings.Fields("id role name provider providerName model modelName persona work rules skills active version updated")).AddRow(
			4, -4, "reviewer", 1, "demo", "test", "test", 20, 21, "[]", "[22]", 0, 1, time.Now()))
	mock.ExpectQuery("SELECT id,kind,content FROM oa_prompt").WithArgs(int64(20), int64(21), int64(22)).WillReturnRows(
		sqlmock.NewRows([]string{"id", "kind", "content"}).AddRow(20, "persona", "P").AddRow(21, "work", "W").AddRow(22, "skill", "S"))
	mock.ExpectQuery("SELECT name,content FROM oa_prompt").WillReturnRows(sqlmock.NewRows([]string{"name", "content"}).AddRow("common", "C").AddRow("output_review", "O"))
	mock.ExpectRollback()
	for _, d := range platformTools(nil, nil, db, nil) {
		if d.name == "preview_ai_agent_prompt" {
			data, err := d.run(t.Context(), json.RawMessage(`{"id":"4"}`), nil)
			if err != nil || !strings.Contains(fmt.Sprint(data), "C\n\nP\n\nW\n\nO\n\nS") {
				t.Fatalf("%v %v", data, err)
			}
		}
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestVersionedPermissionEdit(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // SQL mock.
	s := NewTokenService(NewTokenRepository(db, nil))
	for _, ver := range []int64{1, 2} {
		mock.ExpectBegin()
		mock.ExpectQuery("SELECT .* FROM mcp_tokens WHERE id=.* FOR UPDATE").WithArgs(int64(99)).WillReturnRows(
			sqlmock.NewRows(strings.Split(tokenColumns, ",")).AddRow(99, "demo", "hash", 2, 7, time.Now(), nil, nil, nil))
		if ver == 1 {
			mock.ExpectRollback()
		} else {
			mock.ExpectQuery("SELECT token_id,permission_key FROM mcp_function_grant").WithArgs("platform", int64(99)).WillReturnRows(sqlmock.NewRows([]string{"token_id", "permission_key"}).AddRow(99, readCallbacks).AddRow(99, writeAI))
			mock.ExpectExec("DELETE FROM mcp_function_grant").WithArgs("platform", int64(99), writeAI).WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectExec("UPDATE mcp_tokens SET ver=ver\\+1,revoked_at=").WithArgs(nil, sqlmock.AnyArg(), int64(99)).WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectCommit()
		}
		item, err := s.UpdateToken(t.Context(), 99, ver, []string{readCallbacks})
		if ver == 1 && err != ErrTokenChanged || ver == 2 && (err != nil || item.Version != 3 || !slices.Equal(item.Permissions, []string{readCallbacks})) {
			t.Fatalf("update returned %v %v", item, err)
		}
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestReadAuditAndDescriptionFailure(t *testing.T) {
	calls := 0
	var events []callRecord
	d := ToolsDependencies{
		audit:        func(_ context.Context, _ SQLExecutor, r callRecord) error { events = append(events, r); return nil },
		descriptions: func(_ context.Context, keys []string) (map[string]string, error) { return map[string]string{}, nil },
	}
	tool := diagnostic("get_authorizer", readAuthorizers, "appid", "", func(_ context.Context, q filters) (any, error) { calls++; return q.appid, nil })
	ctx := context.WithValue(t.Context(), identityKey{}, TokenIdentity{TokenID: "90", OwnerID: 7, Permissions: []string{readAuthorizers}})
	ctx = context.WithValue(ctx, requestIDKey{}, "request-1")
	request := &sdk.CallToolRequest{Params: &sdk.CallToolParamsRaw{Name: tool.name, Arguments: json.RawMessage(`{"appid":"wx123"}`)}}
	result, err := d.handler(tool)(ctx, request)
	if err != nil || calls != 0 || !result.IsError || !strings.Contains(string(result.StructuredContent.(json.RawMessage)), "request-1") {
		t.Fatalf("missing description result: %+v %v", result, err)
	}
	d.descriptions = func(_ context.Context, keys []string) (map[string]string, error) {
		return map[string]string{keys[0]: "fixture"}, nil
	}
	result, err = d.handler(tool)(ctx, request)
	if err != nil || calls != 1 || result.IsError {
		t.Fatalf("read result: %+v %v", result, err)
	}
	if len(events) != 2 || !strings.Contains(fmt.Sprint(events), "appid:wx123") {
		t.Fatalf("missing target: %v", events)
	}
}

func TestReconcileNoRefresh(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // SQL mock.
	mock.ExpectQuery("SELECT c.component_appid,c.value FROM component_secret .*c.expires_at>NOW").WillReturnRows(sqlmock.NewRows([]string{"component_appid", "value"}))
	d := diagnostics{db: db}
	_, err = d.previewReconcile(t.Context(), filters{})
	if code, _ := toolError(err); code != "NOT_VERIFIED" {
		t.Fatalf("missing token error %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestPermissionPreviewMatchesRegistration(t *testing.T) {
	defs := platformTools(nil, nil, nil, nil)
	permissions := PlatformPermissions()
	used := map[string]bool{}
	for _, p := range permissions {
		if len(p.Tools) == 0 || !validPermissions(append([]string{p.Key}, p.Requires...)) {
			t.Fatal("invalid permission", p)
		}
		for _, name := range p.Tools {
			if used[name] {
				t.Errorf("duplicate grant %s", name)
			}
			used[name] = true
			for _, def := range defs {
				if def.name == name && (!def.allowed(append([]string{p.Key}, p.Requires...)) || def.allowed(p.Requires)) {
					t.Errorf("grant %s for %s differs from registration", p.Key, name)
				}
			}
		}
	}
	if len(used) != len(defs) {
		t.Errorf("preview %d, registry %d", len(used), len(defs))
	}
	for _, def := range defs {
		if !used[def.name] {
			t.Error("missing tool in preview", def.name)
		}
	}
}

func TestCostAnalysisIncludesRunFilterAndDeduplicatesCharges(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // SQL mock.
	mock.ExpectQuery("WITH matched AS .*FROM oa_ai_usage .*run_key=.*SELECT DISTINCT credit_id FROM matched.*e.state='settled'").
		WithArgs(int64(86400000), int64(172800000), int64(5), int64(5), "run-9", "run-9").
		WillReturnRows(sqlmock.NewRows([]string{"calls", "unknown_count", "cost", "estimated_cost", "charged_points"}).AddRow(2, 0, "0.01", "0", "42"))
	for _, d := range platformTools(nil, nil, db, nil) {
		if d.name == "get_ai_cost_analysis" {
			data, err := d.run(t.Context(), json.RawMessage(`{"tenant_id":"5","run_key":"run-9","until":"1970-01-03T00:00:00Z"}`), nil)
			if err != nil || !strings.Contains(fmt.Sprint(data), "charged_points:42") {
				t.Fatalf("unexpected report %v %v", data, err)
			}
		}
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyGrantListShowsOriginalToolsOnly(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // SQL mock.
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT id,label,fingerprint,ver,created_by,created_at,expires_at,last_used_at,revoked_at FROM mcp_tokens ORDER BY").WillReturnRows(
		sqlmock.NewRows(strings.Split(tokenColumns, ",")).AddRow(99, "demo", "hash", 1, 7, time.Now(), nil, nil, nil).AddRow(100, "empty", "hash", 1, 7, time.Now(), nil, nil, nil))
	rows := sqlmock.NewRows([]string{"token_id", "permission_key"})
	for _, key := range originalGrants {
		rows.AddRow(99, key)
	}
	mock.ExpectQuery("SELECT token_id,permission_key FROM mcp_function_grant").WithArgs("platform", int64(99), int64(100)).WillReturnRows(rows)
	mock.ExpectRollback()
	views, err := NewTokenService(NewTokenRepository(db, nil)).ListTokens(t.Context())
	if err != nil || len(views) != 2 || !slices.Equal(views[0].Permissions, originalGrants) || views[1].Permissions == nil || len(views[1].Permissions) != 0 {
		t.Fatalf("list %v %v", views, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

type imageAccessCatalog struct{ ModelCatalog }

func (imageAccessCatalog) ModelAccessDetail(_ context.Context, id int64) (oaedit.AccessPayload, error) {
	return oaedit.AccessPayload{RequestBody: fmt.Sprintf("prompt-%d", id), Failure: "InvalidParameter", ResponseBody: "private-image"}, nil
}

func TestImageAccessDetail(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // SQL mock.
	for _, d := range platformTools(nil, imageAccessCatalog{}, db, nil) {
		if d.name != "get_image_access_detail" {
			continue
		}
		if d.allowed([]string{readCosts, readImage, readAI}) || !d.allowed([]string{"image.access.read"}) {
			t.Fatal("image prompts need a separate grant")
		}
		query := "FROM oa_ai_model_access WHERE id=.*operation IN \\('generate_cover','generate_image','query_image'\\)"
		mock.ExpectQuery(query).WithArgs(int64(10)).WillReturnRows(sqlmock.NewRows([]string{"request_id"}).AddRow("ark-req"))
		data, err := d.run(t.Context(), json.RawMessage(`{"id":"10"}`), nil)
		got := fmt.Sprint(data)
		if err != nil || !strings.Contains(got, "prompt-10") || !strings.Contains(got, "ark-req") || !strings.Contains(got, "InvalidParameter") || strings.Contains(got, "private-image") {
			t.Fatalf("image record: %v %v", data, err)
		}
		mock.ExpectQuery(query).WithArgs(int64(4)).WillReturnRows(sqlmock.NewRows([]string{"request_id"}))
		if _, err = d.run(t.Context(), json.RawMessage(`{"id":"4"}`), nil); err == nil {
			t.Fatal("text access allowed")
		}
		if err = mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Fatal("missing image detail tool")
}

func TestPlatformP1P2Grants(t *testing.T) {
	if n := len(PlatformPermissions()); n != 32 {
		t.Fatalf("expected 18 general and 14 approval permissions, got %d", n)
	}
}
