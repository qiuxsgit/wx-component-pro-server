package officialcontent

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type publishTestAccount struct{}

func (publishTestAccount) Invalidate(context.Context, string) error      { return nil }
func (publishTestAccount) Token(context.Context, string) (string, error) { return "test-token", nil }
func (publishTestAccount) GetProfile(context.Context, string) (*authorizer.Profile, error) {
	return &authorizer.Profile{AccountType: 1, AuthStatus: authorizer.AuthStatusAuthorized, FuncIDs: []int{7, 11}}, nil
}

func TestPublishTransactions(t *testing.T) {
	dsn := os.Getenv("WXCP_OFFICIAL_CONTENT_TEST_DSN")
	if dsn == "" {
		t.Skip("set WXCP_OFFICIAL_CONTENT_TEST_DSN to a disposable MySQL database with official_publish_job")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := t.Context()
	const draftJSON = `{"news_item":[{"title":"第一篇","thumb_media_id":"cover-1","content":"<p>正文一</p>"},{"title":"第二篇","thumb_media_id":"cover-2","content":"<p>正文二</p>"}]}`
	entered, release := make(chan struct{}), make(chan struct{})
	var mode atomic.Int32
	var submissions atomic.Int32
	wechat := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cgi-bin/draft/get":
			_, _ = io.WriteString(w, draftJSON)
		case "/cgi-bin/freepublish/submit":
			submissions.Add(1)
			switch mode.Load() {
			case 0:
				close(entered)
				<-release
				_, _ = io.WriteString(w, `{"publish_id":9007199254740993,"msg_data_id":123}`)
			case 1:
				w.WriteHeader(http.StatusBadGateway)
			default:
				_, _ = io.WriteString(w, `{"errcode":45009,"errmsg":"quota"}`)
			}
		case "/cgi-bin/freepublish/get":
			_, _ = io.WriteString(w, `{"publish_id":"9007199254740993","publish_status":1}`)
		default:
			t.Errorf("unexpected WeChat call %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(wechat.Close)
	mem := cache.NewLocal()
	repo := NewRepository(db, idgen.New(mem, time.Now().UnixNano(), 1))
	svc := New(Deps{Wx: wxopen.NewClient(wxopen.WithBaseURL(wechat.URL)), Profiles: publishTestAccount{}, Tokens: publishTestAccount{}, Cache: mem, Jobs: repo})
	scope := Scope{TenantID: 1, AppID: "wx" + rand.Text(), Recheck: func(context.Context) error { return nil }}
	foreign := scope
	foreign.TenantID = 2

	draft, err := svc.GetDraft(ctx, scope.AppID, "draft-1")
	if err != nil {
		t.Fatal(err)
	}
	type submitted struct {
		job PublishJob
		err error
	}
	first := make(chan submitted, 1)
	go func() {
		job, err := svc.SubmitPublish(ctx, scope, draft.MediaID, draft.Revision)
		first <- submitted{job, err}
	}()
	select {
	case <-entered:
	case result := <-first:
		t.Fatalf("submit never reached WeChat: %+v", result)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for WeChat request")
	}
	duplicate, secondErr := svc.SubmitPublish(ctx, scope, draft.MediaID, draft.Revision)
	close(release)
	result := <-first
	if secondErr != nil || result.err != nil || result.job.ID != duplicate.ID || submissions.Load() != 1 || result.job.Status != "processing" {
		t.Fatalf("first=%+v duplicate=%+v %v count=%d", result, duplicate, secondErr, submissions.Load())
	}
	blocked := PublishJob{tenantID: foreign.TenantID, appID: scope.AppID, MediaID: draft.MediaID, revision: draft.Revision, Status: "submitting", SubmittedAt: time.Now(), Articles: draft.Articles}
	if err := repo.create(ctx, &blocked); !errors.Is(err, ErrDraftBusy) {
		t.Fatalf("SQL did not enforce the active slot: %v", err)
	}
	const failed = `<xml><PublishEventInfo><publish_id>9007199254740993</publish_id><publish_status>4</publish_status><fail_idx>2</fail_idx></PublishEventInfo></xml>`
	if err := svc.Handle(ctx, &callback.Message{AuthorizerAppid: "wx-other", Raw: []byte(failed)}); err != nil {
		t.Fatal(err)
	}
	unaffected, err := svc.GetPublishJob(ctx, scope, result.job.ID)
	if err != nil || unaffected.Status != "processing" {
		t.Fatalf("other account callback touched the job: %+v %v", unaffected, err)
	}
	if err := svc.Handle(ctx, &callback.Message{AuthorizerAppid: scope.AppID, Raw: []byte(failed)}); err != nil {
		t.Fatal(err)
	}
	rejected, err := svc.GetPublishJob(ctx, scope, result.job.ID)
	if err != nil || rejected.Status != "failed" || len(rejected.Failed) != 1 || rejected.Failed[0] != 2 {
		t.Fatalf("failed article not recorded: %+v %v", rejected, err)
	}

	mode.Store(1)
	unknown, err := svc.SubmitPublish(ctx, scope, draft.MediaID, draft.Revision)
	if err != nil || unknown.Status != "unknown" || submissions.Load() != 2 {
		t.Fatalf("ambiguous submission: %+v %v", unknown, err)
	}
	again, err := svc.SubmitPublish(ctx, scope, draft.MediaID, draft.Revision)
	if err != nil || again.ID != unknown.ID || submissions.Load() != 2 {
		t.Fatalf("ambiguous submission was retried: %+v %v", again, err)
	}
	if _, err := svc.GetPublishJob(ctx, foreign, unknown.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old tenant record was visible: %v", err)
	}
	if err := svc.ResolvePublishBlock(ctx, foreign, draft.MediaID); err != nil {
		t.Fatal(err)
	}
	mode.Store(2)
	next, err := svc.SubmitPublish(ctx, foreign, draft.MediaID, draft.Revision)
	if err != nil || next.Status != "failed" || next.SubmitCode != 45009 || submissions.Load() != 3 {
		t.Fatalf("new tenant attempt after resolution: %+v %v", next, err)
	}
}
