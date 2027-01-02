package projectmcp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaclient"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
)

func TestConfirmBindsUserAndOneUse(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	s := &project.Store{DB: db}
	d := Services{Cache: cache.NewLocal(), Origins: testOrigins}
	i := project.Identity{Actor: project.Actor{TenantID: 1, UserID: 2}, Token: project.Token{ID: 3, Version: 4, Name: "test"}}
	raw := json.RawMessage(`{"phone":"13800001234","role":"user"}`)
	ticket, err := d.request(t.Context(), i, target{}, "invite_member", raw)
	if err != nil || !strings.HasPrefix(ticket.URL, "https://console.example.com/tenants/1/settings/profile?") {
		t.Fatal(ticket, err)
	}
	if _, err = d.Pending(t.Context(), s, project.Actor{TenantID: 1, UserID: 99}, ticket.ID, true); err == nil {
		t.Fatal("other user was allowed")
	}
	mockScope(m, `{"grants":["team.invite"]}`, 1)
	pending, err := d.Pending(t.Context(), s, i.Actor, ticket.ID, true)
	if err != nil || pending.Tool != "invite_member" || string(pending.Arguments) != string(raw) {
		t.Fatal(pending, err)
	}
	if _, err = d.Pending(t.Context(), s, i.Actor, ticket.ID, true); err == nil {
		t.Fatal("ticket replay")
	}
	if err = m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
func TestApprovalPreviewRedactsAudience(t *testing.T) {
	p := PendingAction{Tool: "mass_send", Arguments: json.RawMessage(`{"appid":"x","audience":{"kind":"openids","openids":["hidden"]}}`)}
	if b, _ := json.Marshal(p.Preview()); strings.Contains(string(b), "hidden") || !strings.Contains(string(b), "count") {
		t.Fatal(string(b))
	}
}
func TestNoProjectEscalation(t *testing.T) {
	a := access{role: 1, token: project.Token{Grants: []string{"project.create"}}}
	if !ValidToken(a.token) || !a.visible("create_project") || a.visible("list_projects") {
		t.Fatal("creating a project must not require read access to other projects")
	}
	got := retainUnmanaged([]string{"other", "old"}, []string{"new"}, project.Token{AppIDs: []string{"old", "new"}})
	if strings.Join(got, ",") != "other,new" {
		t.Fatal(got)
	}
}

func TestRelinkAllAccessibleAccounts(t *testing.T) {
	got := retainUnmanaged([]string{"old", "other"}, []string{"new"}, project.Token{AllAppIDs: true})
	if !slices.Equal(got, []string{"new"}) {
		t.Fatal(got)
	}
}

func TestApprovalResultRequiresOriginalGrant(t *testing.T) {
	ctx := t.Context()
	d := Services{Cache: cache.NewLocal()}
	i := project.Identity{Actor: project.Actor{TenantID: 1, UserID: 2}, Token: project.Token{ID: 3, Version: 4, Grants: []string{"team.invite"}}}
	a := access{token: i.Token, role: 1}
	p := PendingAction{Actor: i.Actor, TokenID: i.ID, TokenVersion: i.Version, Tool: "invite_member"}
	key := strings.Repeat("x", 26)
	if err := d.Record(ctx, key, p, "completed", map[string]bool{"completed": true}); err != nil {
		t.Fatal(err)
	}
	raw := json.RawMessage(`{"request_id":"` + key + `"}`)
	if _, err := d.result(ctx, i, a, raw); err != nil {
		t.Fatal(err)
	}
	a.role = 3
	if _, err := d.result(ctx, i, a, raw); err == nil {
		t.Fatal("stale role")
	}
	a.role = 1
	i.ID++
	if _, err := d.result(ctx, i, a, raw); err == nil {
		t.Fatal("another token")
	}
}
func TestActionsIncludeConditionalResult(t *testing.T) {
	catalog := Actions()
	if !slices.Contains(catalog["mp.commit"], "get_mcp_operation_result") || slices.Contains(catalog["oa.read"], "get_mcp_operation_result") || slices.Contains(actions["mp.commit"], "get_mcp_operation_result") {
		t.Fatal("confirmation result visibility")
	}
}

func TestMassConfirmationWithLiveDraft(t *testing.T) {
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Tool     string
			Approved bool
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.Approved {
			t.Error("preview requested a write")
		}
		calls++
		switch req.Tool {
		case "get_wechat_draft":
			_, _ = w.Write([]byte(`{"data":{"revision":"rv","articles":[{"title":"第一篇"},{"title":"第二篇"}]}}`))
		case "estimate_mass_audience":
			_, _ = w.Write([]byte(`{"data":{"count":72,"batches":1}}`))
		default:
			t.Error(req.Tool)
		}
	}))
	defer upstream.Close()
	client, err := oaclient.New(upstream.URL, "ak_test", strings.Repeat("s", 32))
	if err != nil {
		t.Fatal(err)
	}
	d := Services{Cache: cache.NewLocal(), Origins: testOrigins, OA: client}
	i := project.Identity{Actor: project.Actor{TenantID: 1, UserID: 2}, Token: project.Token{ID: 3, Version: 4}}
	target := target{AppID: "wxA", Binding: "5"}
	payload := json.RawMessage(`{"appid":"wxA","media_id":"abc","revision":"rv","audience":{"kind":"all"}}`)
	link, err := d.request(t.Context(), i, target, "mass_send", payload)
	if err != nil {
		t.Fatal(err)
	}
	body, _, _ := d.Cache.Get(t.Context(), pendingPrefix+link.ID)
	if !strings.Contains(body, "第二篇") || !strings.Contains(body, "72") || calls != 2 {
		t.Fatal(body)
	}
	if _, err = d.request(t.Context(), i, target, "mass_send", json.RawMessage(strings.Replace(string(payload), "rv", "stale", 1))); err == nil {
		t.Fatal("accepted stale revision")
	}
}

func TestSignedApprovalUsesOnlyStoredArguments(t *testing.T) {
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var req struct {
			Approved  bool
			Tool      string
			Arguments struct {
				AppID  string `json:"appid"`
				Config struct{ Version int }
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !req.Approved || req.Tool != "update_auto_reply" || req.Arguments.AppID != "wxA" || req.Arguments.Config.Version != 9 {
			t.Errorf("wrong signed request %v, %v", req, err)
		}
		_, _ = w.Write([]byte(`{"data":{"version":10}}`))
	}))
	defer upstream.Close()
	client, err := oaclient.New(upstream.URL, "ak_test", strings.Repeat("s", 32))
	if err != nil {
		t.Fatal(err)
	}
	d := Services{Cache: cache.NewLocal(), Origins: testOrigins, OA: client}
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	i := project.Identity{Actor: project.Actor{TenantID: 1, UserID: 2}, Token: project.Token{ID: 3, Version: 4, Grants: []string{"oa.reply", "oa.reply_edit"}, AppIDs: []string{"wxA"}}}
	acct := target{AppID: "wxA", Binding: "5", Kind: 1}
	payload := json.RawMessage(`{"appid":"wxA","config":{"version":9,"enabled":false,"rules":[]}}`)
	if _, err = d.oaCall(t.Context(), i, acct, "update_auto_reply", payload, arguments{}, "req"); err == nil {
		t.Fatal("unsigned approval path accepted")
	}
	link, err := d.request(t.Context(), i, acct, "update_auto_reply", payload)
	if err != nil || calls != 0 {
		t.Fatal("wrote before approval", err)
	}
	s := &project.Store{DB: db}
	mockScope(m, `{"grants":["oa.reply"],"appids":["wxA"]}`, 1)
	if _, err = d.Pending(t.Context(), s, i.Actor, link.ID, true); err == nil {
		t.Fatal("revoked permission")
	}
	valid := `{"grants":["oa.reply","oa.reply_edit"],"appids":["wxA"]}`
	mockScope(m, valid, 1)
	p, err := d.Pending(t.Context(), s, i.Actor, link.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = d.ExecuteConfirmed(t.Context(), s, p, "req"); err != nil || calls != 1 {
		t.Fatal(calls, err)
	}
	if _, err = d.Pending(t.Context(), s, i.Actor, link.ID, true); err == nil {
		t.Fatal("replayed request")
	}
	if err = m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
func TestToolCatalogForAllGrants(t *testing.T) {
	a := access{role: 1, developer: true, hasProjects: true, oa: true, token: project.Token{All: true, AppIDs: []string{"mp", "oa"}}, accounts: []target{{Kind: 1, AppID: "oa", Binding: "15", Funcs: []int{7, 11, 15}, Status: 1, Verified: true, ServiceAccount: true}, {Kind: 2, AppID: "mp", Status: 1, Binding: "16", Funcs: []int{18}}}}
	for g := range actions {
		a.token.Grants = append(a.token.Grants, g)
	}
	if !ValidToken(a.token) {
		t.Fatal("invalid complete grant")
	}
	catalog := map[string]bool{}
	for _, names := range Actions() {
		for _, n := range names {
			catalog[n] = true
		}
	}
	for n := range extra {
		if !a.visible(n) || !catalog[n] {
			t.Error(n)
		}
	}
	if len(catalog) != len(tools)+len(extra) || len(catalog) != 108 {
		t.Fatal("unexpected tool total", len(catalog))
	}
}
