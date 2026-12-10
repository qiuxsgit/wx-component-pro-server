package userapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/aicredit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
)

type creditReaderProbe struct {
	workspace, calls int64
	filter           string
	cursor           aicredit.LedgerCursor
	limit            int
}

func (p *creditReaderProbe) Balance(_ context.Context, workspace int64) (aicredit.Balance, error) {
	p.workspace, p.calls = workspace, p.calls+1
	return aicredit.Balance{}, nil
}

func (p *creditReaderProbe) ListLedger(_ context.Context, workspace int64, filter string, cursor aicredit.LedgerCursor, limit int) (aicredit.LedgerPage, error) {
	p.workspace, p.calls = workspace, p.calls+1
	p.filter, p.cursor, p.limit = filter, cursor, limit
	return aicredit.LedgerPage{Items: []aicredit.LedgerItem{{ID: 9007199254740993, Kind: "run", Operation: "draft", Change: -3, AvailableAfter: 17, RecordedAt: 21}}, Total: 1}, nil
}

func TestWorkspaceCreditsScopeAndProjection(t *testing.T) {
	f := newFixture(t)
	f.router = gin.New()
	scopes := &scopeData{role: tenantperm.RoleUser, status: tenant.StatusActive}
	reader := &creditReaderProbe{}
	New(Deps{Accounts: f.accounts, SMS: f.codes, Cache: f.cache, Sessions: usersession.NewStore(f.cache),
		Management: scopes, WorkspaceCredits: reader}).Register(f.router.Group("/api/v1"))
	cookie := f.loginSMS(t)
	get := func(path string) response {
		t.Helper()
		res, _ := f.request(t, http.MethodGet, "/tenants/"+path, "", cookie)
		return res
	}
	if res := get("2/ai-credits/balance"); res.Code != 404 || reader.calls != 0 {
		t.Fatalf("another workspace balance: %+v calls=%d", res, reader.calls)
	}
	scopes.role = 0
	if res := get("1/ai-credits/ledger"); res.Code != 404 || reader.calls != 0 {
		t.Fatalf("non-member ledger: %+v calls=%d", res, reader.calls)
	}
	scopes.role = tenantperm.RoleUser
	if res := get("1/ai-credits/balance"); res.Code != 200 || reader.workspace != 1 ||
		string(res.Data) != `{"available":"0","frozen":"0","charged":"0","settlement_retry_after_ms":10000}` {
		t.Fatalf("empty balance: %s", res.Data)
	}
	for _, query := range []string{"filter=invalid", "before_id=20", "limit=51"} {
		if res := get("1/ai-credits/ledger?" + query); res.Code != 400 || reader.calls != 1 {
			t.Fatalf("invalid %q: %+v calls=%d", query, res, reader.calls)
		}
	}
	res := get("1/ai-credits/ledger?filter=spend&before_id=9007199254740999&before_at=30&limit=10")
	if res.Code != 200 || reader.workspace != 1 || reader.filter != "spend" || reader.limit != 10 ||
		reader.cursor != (aicredit.LedgerCursor{ID: 9007199254740999, RecordedAt: 30}) {
		t.Fatalf("ledger: %+v probe=%+v", res, reader)
	}
	var page struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(res.Data, &page); err != nil || len(page.Items) != 1 ||
		string(page.Items[0]) != `{"id":"9007199254740993","kind":"run","operation":"draft","change":"-3","available_after":"17","recorded_at":21}` {
		t.Fatalf("ledger fields: %s", res.Data)
	}
}
