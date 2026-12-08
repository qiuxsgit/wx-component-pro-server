package userapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/officialcontent"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
)

const aiTestPath = "/api/v1/tenants/1/authorizers/wxtest/content"

type aiTestModel func(context.Context, string, string, func(string) error) error

func (m aiTestModel) Stream(ctx context.Context, system, user string, emit func(string) error) error {
	return m(ctx, system, user, emit)
}

func newAIFixture(t *testing.T, agent *oaedit.Agent) (*gin.Engine, *http.Cookie, *scopeData, *officialProfileProbe) {
	t.Helper()
	f := newFixture(t)
	f.router = gin.New()
	scopes := &scopeData{role: tenantperm.RoleUser, status: tenant.StatusActive, owner: 1, assigned: true, granted: true}
	profile := &officialProfileProbe{profile: authorizer.Profile{AccountType: 1, AuthStatus: authorizer.AuthStatusAuthorized, FuncIDs: []int{11}}}
	New(Deps{Accounts: f.accounts, SMS: f.codes, Cache: f.cache, Sessions: usersession.NewStore(f.cache),
		Management: scopes, Ownership: scopes, OfficialContent: officialcontent.New(officialcontent.Deps{Profiles: profile}), OfficialAI: agent, Oplog: f.logs}).Register(f.router.Group("/api/v1"))
	return f.router, f.loginSMS(t), scopes, profile
}

func aiRequest(ctx context.Context, base string, cookie *http.Cookie) *http.Request {
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, base+aiTestPath+"/ai", strings.NewReader(`{"operation":"write","instruction":"写一段"}`))
	req.AddCookie(cookie)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Workspace-Request", "1")
	return req
}

func TestOfficialAIAccountScope(t *testing.T) {
	var calls atomic.Int32
	agent := oaedit.NewAgent(aiTestModel(func(_ context.Context, _, _ string, emit func(string) error) error {
		calls.Add(1)
		return emit("正文")
	}))
	router, cookie, scopes, profile := newAIFixture(t, agent)
	assertDenied := func(removeHeader bool, code string) {
		t.Helper()
		req := aiRequest(t.Context(), "", cookie)
		if removeHeader {
			req.Header.Del("X-Workspace-Request")
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if !strings.Contains(w.Body.String(), `"code":`+code) || calls.Load() != 0 {
			t.Fatalf("body=%s calls=%d", w.Body, calls.Load())
		}
	}
	scopes.owner = 2
	assertDenied(false, "404")
	scopes.owner, scopes.assigned = 1, false
	assertDenied(false, "404")
	scopes.assigned, scopes.granted = true, false
	assertDenied(false, "403")
	scopes.granted = true
	assertDenied(true, "400")
	profile.profile.FuncIDs = []int{7}
	assertDenied(false, "403")
}

func TestOfficialAIStream(t *testing.T) {
	finish := make(chan struct{})
	agent := oaedit.NewAgent(aiTestModel(func(ctx context.Context, _, _ string, emit func(string) error) error {
		if err := emit("第一段\n\n"); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-finish:
			return emit("第二段")
		}
	}))
	router, cookie, _, _ := newAIFixture(t, agent)
	server := httptest.NewServer(router)
	defer server.Close()
	client := server.Client()
	client.Timeout = 2 * time.Second
	res, err := client.Do(aiRequest(t.Context(), server.URL, cookie))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close() //nolint:errcheck // Test response.
	if !strings.HasPrefix(res.Header.Get("Content-Type"), "application/x-ndjson") {
		t.Fatalf("content type %q", res.Header.Get("Content-Type"))
	}
	reader := json.NewDecoder(res.Body)
	for _, typ := range []string{"stage", "paragraph"} {
		var event oaedit.Event
		if err := reader.Decode(&event); err != nil || event.Type != typ {
			t.Fatalf("want %s before unblocking model, got %+v %v", typ, event, err)
		}
	}
	close(finish)
	for _, typ := range []string{"paragraph", "done"} {
		var event oaedit.Event
		if err := reader.Decode(&event); err != nil || event.Type != typ {
			t.Fatalf("want %s, got %+v %v", typ, event, err)
		}
	}
	var extra json.RawMessage
	if err := reader.Decode(&extra); err != io.EOF {
		t.Fatalf("expected stream EOF, got %s %v", extra, err)
	}
}

func TestOfficialAIHeartbeatAndCancellation(t *testing.T) {
	cancelled := make(chan struct{})
	agent := oaedit.NewAgent(aiTestModel(func(ctx context.Context, _, _ string, _ func(string) error) error {
		<-ctx.Done()
		close(cancelled)
		return ctx.Err()
	}))
	router := gin.New()
	router.POST("/ai", func(c *gin.Context) {
		streamOfficialAI(c, agent, oaedit.Request{Operation: "write", Instruction: "写一段"}, 5*time.Millisecond)
	})
	server := httptest.NewServer(router)
	defer server.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/ai", nil)
	if err != nil {
		t.Fatal(err)
	}
	client := server.Client()
	client.Timeout = 2 * time.Second
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close() //nolint:errcheck // Test response.
	decoder := json.NewDecoder(res.Body)
	for {
		var event oaedit.Event
		if err := decoder.Decode(&event); err != nil {
			t.Fatal(err)
		}
		if event.Type == "heartbeat" {
			break
		}
	}
	cancel()
	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("model did not receive cancellation")
	}
}
