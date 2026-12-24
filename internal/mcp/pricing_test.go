package mcp

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"github.com/DATA-DOG/go-sqlmock"
)

func TestPricingTools(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // mock
	repo := oaedit.NewModelRepository(db, idgen.New(cache.NewLocal(), 1, 1), nil, "", nil, "")
	defs := aiConfigTools(nil, repo)
	desc := map[string]string{}
	for _, def := range defs {
		desc[def.descriptionKey] = def.descriptionKey
	}
	reject := false
	h := NewServer(ToolsDependencies{tools: defs, Tokens: authFunc(func(_ context.Context, token string) (TokenIdentity, error) {
		grants := []string{readPricing, readImage}
		if token == "write" {
			grants = []string{writePricing, writeImage}
		}
		return TokenIdentity{Permissions: grants, OwnerID: 2, TokenID: "1"}, nil
	}), PublicOrigin: func(context.Context) (string, error) { return "https://platform.example", nil },
		descriptions: func(context.Context, []string) (map[string]string, error) { return desc, nil },
		audit: func(_ context.Context, exec SQLExecutor, r callRecord) error {
			if r.ResultCode == "SUCCESS" && (strings.HasPrefix(r.ToolName, "upsert_") || r.ToolName == "set_image_model") {
				if _, ok := exec.(*sql.Tx); !ok || r.ObjectID == nil {
					t.Fatal("write not audited inside transaction")
				}
				if reject {
					return errors.New("audit unavailable")
				}
			}
			return nil
		}})
	rpc := func(token, body string) string {
		t.Helper()
		r := httptest.NewRequest("POST", "https://platform.example/mcp", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("HTTP %d %s", w.Code, w.Body)
		}
		return w.Body.String()
	}
	list := rpc("read", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	for _, name := range []string{"list_model_billing", "list_model_prices", "get_image_model"} {
		if !strings.Contains(list, name) {
			t.Fatalf("missing %s", name)
		}
	}
	if strings.Contains(list, "upsert_model_price") || strings.Contains(list, "set_image_model") {
		t.Fatal("read token can see writes")
	}
	call := func(token, tool, args, code string) string {
		t.Helper()
		body := rpc(token, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"`+tool+`","arguments":`+args+`}}`)
		var res struct {
			Result struct {
				Structured struct {
					Code string
					Data json.RawMessage
				} `json:"structuredContent"`
			}
		}
		if json.Unmarshal([]byte(body), &res) != nil || res.Result.Structured.Code != code {
			t.Fatalf("%s wanted %s: %s", tool, code, body)
		}
		return string(res.Result.Structured.Data)
	}
	call("read", "set_image_model", `{"model_id":null}`, "FORBIDDEN")
	for _, body := range []string{`{}`, `{"model_id":0}`, `{"model_id":""}`, `{"model_id":"-1"}`} {
		call("write", "set_image_model", body, "INVALID_ARGUMENT")
	}
	for _, body := range []string{`{}`, `{"model_id":"9","effective_at":"2026-12-24T00:00:00+08:00","meter":"image_count","output_image_cost":"0.1"}`, `{"model_id":"9","enabled":true,"meter":"image_count","effective_at":"2026-12-24T00:00:00Z","output_image_cost":0.1}`} {
		call("write", "upsert_model_price", body, "INVALID_ARGUMENT")
	}
	begin := func() {
		mock.ExpectBegin()
		mock.ExpectQuery("SELECT id FROM oa_ai_role").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(-1))
	}
	begin()
	mock.ExpectExec("INSERT INTO oa_model_selection").WithArgs(-10, nil, nil).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	call("write", "set_image_model", `{"model_id":null}`, "SUCCESS")
	for _, failed := range []bool{false, true} {
		reject = failed
		begin()
		mock.ExpectQuery("SELECT .* FROM oa_model WHERE id=").WillReturnRows(sqlmock.NewRows([]string{"id", "image_adapter"}).AddRow(9, "toapis"))
		mock.ExpectExec("INSERT INTO oa_model_price").WillReturnResult(sqlmock.NewResult(1, 1))
		want := "SUCCESS"
		if failed {
			mock.ExpectRollback()
			want = "TEMPORARILY_UNAVAILABLE"
		} else {
			mock.ExpectCommit()
		}
		call("write", "upsert_model_price", `{"model_id":"9","enabled":true,"effective_at":"2026-12-24T00:00:00+08:00","meter":"image_count","output_image_cost":"0.20"}`, want)
	}
	reject = false
	providers := func() {
		mock.ExpectQuery("SELECT p.id,p.name,p.base_url").WillReturnRows(sqlmock.NewRows([]string{"id", "name", "base_url", "protocol", "key", "refs"}).AddRow(8, "images", "https://hidden.example", "openai-compatible", true, 0))
	}
	billing := func() {
		mock.ExpectQuery("SELECT m.id,m.provider_id").WillReturnRows(sqlmock.NewRows([]string{"id", "provider_id", "provider_name", "model", "name", "markup", "image_adapter"}).AddRow(9, 8, "images", "custom", "Image", "1", "toapis").AddRow(10, 8, "images", "other", "Other", "2", "seedream"))
	}
	prices := func() {
		mock.ExpectQuery("SELECT id, model_id, effective_at").WillReturnRows(sqlmock.NewRows([]string{"id", "model_id", "effective_at", "miss", "hit", "output", "windows", "enabled", "remark", "config"}).
			AddRow(21, 9, 100, "0", "0", "0", "[]", true, "", `{"meter":"image_count","rates":{"output_image_cost":"0.2"}}`).
			AddRow(22, 10, 4102444800, "0", "0", "0", "[]", true, "", `{"meter":"image_count","rates":{"output_image_cost":"0.3"}}`))
	}
	providers()
	begin()
	mock.ExpectQuery("SELECT p.id,p.name,p.base_url").WillReturnRows(sqlmock.NewRows([]string{"id", "name", "base_url", "protocol", "key", "legacy", "configured", "refs"}).AddRow(8, "images", "https://hidden.example", "openai-compatible", "private-key", "", true, 0))
	mock.ExpectQuery("SELECT id,name,markup FROM oa_model").WillReturnRows(sqlmock.NewRows([]string{"id", "name", "markup"}).AddRow(9, "Image", "1"))
	mock.ExpectQuery("SELECT image_adapter").WillReturnRows(sqlmock.NewRows([]string{"adapter"}).AddRow("toapis"))
	mock.ExpectExec("UPDATE oa_model SET name").WithArgs("Image", "2", "toapis", 9).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	out := call("write", "upsert_model_billing", `{"provider_name":"images","model":"custom","markup":"2"}`, "SUCCESS")
	if strings.Contains(out, "hidden") || strings.Contains(out, "private-key") || !strings.Contains(out, `"image_adapter":"toapis"`) {
		t.Fatal("unexpected billing reply")
	}
	billing()
	if !strings.Contains(call("read", "list_model_billing", "{}", "SUCCESS"), `"provider_id":"8"`) {
		t.Fatal("missing model identity")
	}
	prices()
	out = call("read", "list_model_prices", `{"model_id":"9"}`, "SUCCESS")
	if !strings.Contains(out, `"is_current":true`) || strings.Contains(out, `"model_id":"10"`) {
		t.Fatal(out)
	}
	mock.ExpectQuery("SELECT model_id FROM oa_model_selection").WillReturnRows(sqlmock.NewRows([]string{"model_id"}).AddRow(9))
	billing()
	providers()
	prices()
	out = call("read", "get_image_model", "{}", "SUCCESS")
	if !strings.Contains(out, `"model_id":"9"`) || !strings.Contains(out, `"available":true`) || !strings.Contains(out, "no_effective_price") || strings.Contains(out, "hidden.example") {
		t.Fatal(out)
	}
	begin()
	mock.ExpectQuery("SELECT id,image_adapter FROM oa_model").WillReturnRows(sqlmock.NewRows([]string{"id", "adapter"}).AddRow(9, "toapis"))
	mock.ExpectRollback()
	call("write", "upsert_model_price", `{"model_id":"9","enabled":true,"effective_at":"2026-12-24T00:00:00Z","meter":"image_token","text_input_cost":"1","image_output_cost":"2","image_limits":[{"width":1024,"height":1024,"quality":"medium","input_tokens":10,"output_tokens":50}]}`, "INVALID_ARGUMENT")
	begin()
	mock.ExpectQuery("SELECT id,image_adapter FROM oa_model").WillReturnRows(sqlmock.NewRows([]string{"id", "adapter"}).AddRow(9, ""))
	mock.ExpectQuery("SELECT model_id FROM oa_model_price").WithArgs(21).WillReturnRows(sqlmock.NewRows([]string{"model_id"}).AddRow(10))
	mock.ExpectRollback()
	call("write", "upsert_model_price", `{"id":"21","model_id":"9","meter":"text_token","enabled":true,"effective_at":"2026-12-24T00:00:00Z","input_hit_cost":"0.2","input_miss_cost":"1.2","output_cost":"3.00"}`, "NOT_FOUND")
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
