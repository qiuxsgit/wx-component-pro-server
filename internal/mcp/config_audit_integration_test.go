//go:build integration

package mcp_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mcp"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func TestMCPConfigAuditTransaction(t *testing.T) {
	db := testdb.Open(t)
	ctx := t.Context()
	owner := time.Now().UnixNano()
	prefix := "mcp-it-" + strconv.FormatInt(owner, 10)
	testdb.Exec(t, db, `INSERT INTO admin_user(id,username,password_hash,status,role,created_at,updated_at) VALUES(?,?, '',1,'admin',NOW(6),NOW(6))`, owner, prefix)
	t.Cleanup(func() { testdb.Exec(t, db, `DELETE FROM admin_user WHERE id=?`, owner) })
	ids := testdb.IDGen(t, db, "mcp_tokens", "mcp_function_grant", "mcp_call_logs", "oa_prompt", "oa_prompt_version", "oa_ai_agent", "oa_ai_provider")
	service := mcp.NewTokenService(mcp.NewTokenRepository(db, ids))
	keys := []string{"ai.read", "ai.write", "ai.delete", "pricing.read", "pricing.write", "image.read", "image.write"}
	issued, err := service.IssueToken(ctx, owner, mcp.TokenInput{Label: prefix, Permissions: keys})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testdb.Exec(t, db, `DELETE FROM mcp_call_logs WHERE token_id=?`, issued.ID)
		testdb.Exec(t, db, `DELETE FROM mcp_function_grant WHERE token_kind='platform' AND token_id=?`, issued.ID)
		testdb.Exec(t, db, `DELETE FROM mcp_tokens WHERE id=?`, issued.ID)
	})

	box, err := secretbox.New(strings.Repeat("05", 32))
	if err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{{"id": "audit-model"}}}); err != nil {
			t.Errorf("encode model catalog: %v", err)
		}
	}))
	t.Cleanup(upstream.Close)
	models := oaedit.NewModelRepository(db, ids, box, upstream.URL, nil, "")
	agents := oaedit.NewAgentRepository(models)
	provider, err := models.SaveProvider(ctx, 0, oaedit.ProviderInput{Name: prefix, BaseURL: upstream.URL + "/v1", Protocol: "openai-compatible", APIKey: "audit-fixture-key"})
	if err != nil {
		t.Fatal(err)
	}
	var previous *int64
	if err := db.QueryRowContext(ctx, `SELECT active_agent_id FROM oa_ai_role WHERE id=-1`).Scan(&previous); err != nil {
		t.Fatal(err)
	}
	var billing bool
	if err := db.QueryRowContext(ctx, `SELECT enabled FROM oa_credit_config WHERE id=-1`).Scan(&billing); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testdb.Exec(t, db, `UPDATE oa_ai_role SET active_agent_id=? WHERE id=-1`, previous)
		testdb.Exec(t, db, `UPDATE oa_credit_config SET enabled=? WHERE id=-1`, billing)
		testdb.Exec(t, db, `DELETE FROM oa_ai_agent WHERE provider_id=?`, provider.ID)
		testdb.Exec(t, db, `DELETE FROM oa_ai_provider WHERE id=?`, provider.ID)
		testdb.Exec(t, db, `DELETE v FROM oa_prompt_version v JOIN oa_prompt p ON p.id=v.prompt_id WHERE p.name LIKE ?`, prefix+"-%")
		testdb.Exec(t, db, `DELETE FROM oa_prompt WHERE name LIKE ?`, prefix+"-%")
	})
	testdb.Exec(t, db, `UPDATE oa_ai_role SET active_agent_id=NULL WHERE id=-1`)
	testdb.Exec(t, db, `UPDATE oa_credit_config SET enabled=0 WHERE id=-1`)

	settings := platformsetting.NewRepository(db, nil)
	origin := settings.PlatformBaseURL
	previousOrigin, err := origin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const setAddress = "UPDATE system_config SET config_value=? WHERE singleton IS NULL AND config_key='platform_base_url'"
	t.Cleanup(func() { testdb.Exec(t, db, setAddress, previousOrigin) })
	testdb.Exec(t, db, setAddress, "https://admin.example")
	good := mcp.NewPlatformHandler(service, agents, models, db, ids, origin)
	invoke := func(h http.Handler, tool string, args map[string]any, want string) json.RawMessage {
		t.Helper()
		body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args}})
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "https://admin.example/mcp", strings.NewReader(string(body)))
		r.Header.Set("Authorization", "Bearer "+issued.Secret)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var reply struct {
			Result struct {
				Structured struct {
					Code string          `json:"code"`
					Data json.RawMessage `json:"data"`
				} `json:"structuredContent"`
			}
		}
		if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || w.Code != http.StatusOK || reply.Result.Structured.Code != want {
			t.Fatalf("%s: HTTP %d, %s; want %s (decode: %v)", tool, w.Code, w.Body, want, err)
		}
		return reply.Result.Structured.Data
	}
	assetName := prefix + "-rule"
	invoke(good, "upsert_ai_rule", map[string]any{"name": assetName, "content": "original"}, "SUCCESS")
	var collision int64
	if err := db.QueryRowContext(ctx, `SELECT id FROM mcp_call_logs WHERE token_id=? AND result_code='SUCCESS'`, issued.ID).Scan(&collision); err != nil {
		t.Fatal(err)
	}
	assertSuccessCount := func(want int) {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM mcp_call_logs WHERE token_id=? AND result_code='SUCCESS'`, issued.ID).Scan(&n); err != nil || n != want {
			t.Fatalf("success audit rows = %d, want %d (err=%v)", n, want, err)
		}
	}
	assertSuccessCount(1)
	var failureLane int64
	failing := func() http.Handler {
		// The first real audit INSERT collides with the already committed audit row.
		// The subsequent failure record must not consume the normal allocator's
		// next ID or collide with a previous injected failure record.
		failureLane += 1_000_000
		return mcp.NewPlatformHandler(service, agents, models, db, idgen.New(cache.NewLocal(), collision, failureLane), origin)
	}
	invoke(failing(), "upsert_ai_rule", map[string]any{"name": assetName, "expected_version": 1, "content": "changed"}, "TEMPORARILY_UNAVAILABLE")
	invoke(failing(), "delete_ai_rule", map[string]any{"name": assetName, "expected_version": 1}, "TEMPORARILY_UNAVAILABLE")
	var content string
	var historyCount int
	if err := db.QueryRowContext(ctx, `SELECT p.content,(SELECT COUNT(*) FROM oa_prompt_version v WHERE v.prompt_id=p.id) FROM oa_prompt p WHERE p.kind='rule' AND p.name=?`, assetName).Scan(&content, &historyCount); err != nil || content != "original" || historyCount != 1 {
		t.Fatalf("failed audit changed rule or history: content=%q versions=%d err=%v", content, historyCount, err)
	}
	assertSuccessCount(1)
	for _, kind := range []string{"persona", "work", "skill"} {
		invoke(good, "upsert_ai_"+kind, map[string]any{"name": prefix + "-" + kind, "content": "fixture"}, "SUCCESS")
	}
	for _, suffix := range []string{"-first", "-second"} {
		invoke(good, "upsert_ai_agent", map[string]any{"name": prefix + suffix, "role": "write", "provider_name": prefix, "model": "audit-model", "persona_name": prefix + "-persona", "work_name": prefix + "-work", "skill_names": []string{prefix + "-skill"}}, "SUCCESS")
	}
	invoke(good, "upsert_ai_agent", map[string]any{"name": prefix + "-first", "expected_version": 1, "enabled": true, "expected_active_id": nil}, "SUCCESS")
	assertSuccessCount(7)
	var firstID int64
	if err := db.QueryRowContext(ctx, `SELECT id FROM oa_ai_agent WHERE name=?`, prefix+"-first").Scan(&firstID); err != nil {
		t.Fatal(err)
	}
	replace := map[string]any{"name": prefix + "-second", "expected_version": 1, "enabled": true, "expected_active_id": strconv.FormatInt(firstID, 10)}
	invoke(failing(), "upsert_ai_agent", replace, "TEMPORARILY_UNAVAILABLE")
	var activeID, firstVersion, secondVersion int64
	if err := db.QueryRowContext(ctx, `SELECT r.active_agent_id,a.version,b.version FROM oa_ai_role r JOIN oa_ai_agent a ON a.id=? JOIN oa_ai_agent b ON b.name=? WHERE r.id=-1`, firstID, prefix+"-second").Scan(&activeID, &firstVersion, &secondVersion); err != nil || activeID != firstID || firstVersion != 2 || secondVersion != 1 {
		t.Fatalf("failed audit changed activation: active=%d first=%d second=%d err=%v", activeID, firstVersion, secondVersion, err)
	}
	assertSuccessCount(7)
	invoke(good, "upsert_ai_agent", replace, "SUCCESS")
	assertSuccessCount(8)
	list := string(invoke(good, "list_ai_agents", map[string]any{}, "SUCCESS"))
	if !strings.Contains(list, `"persona_name":"`+prefix+`-persona"`) || strings.Contains(list, "audit-fixture-key") || strings.Contains(list, upstream.URL) {
		t.Fatalf("Agent list does not expose safe named references: %s", list)
	}
}
