//go:build integration

package officialcontent

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/aicredit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/gfs"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

type imageBillingProbe struct {
	mu       sync.Mutex
	entry    aicredit.Entry
	finishes int
	usage    *oaedit.ImageUsage
}

func (b *imageBillingProbe) QuoteImage(context.Context, int64, oaedit.ImageSpec) (aicredit.ImageQuote, error) {
	return aicredit.ImageQuote{Points: 30, Exact: true, Enabled: true, Meter: oaedit.ImageCount}, nil
}

func (b *imageBillingProbe) BeginImage(_ context.Context, in aicredit.ImageBegin) (aicredit.Entry, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.entry.ID != 0 {
		return b.entry, aicredit.ErrAlreadyStarted
	}
	if in.ConfirmedPoints != 30 {
		return aicredit.Entry{}, aicredit.ErrQuoteChanged
	}
	b.entry = aicredit.Entry{ID: 72, Held: 30, State: aicredit.Running, DeadlineAt: in.Deadline.Unix()}
	return b.entry, nil
}

func (b *imageBillingProbe) FinishImage(_ context.Context, in aicredit.ImageFinish) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.entry.State == aicredit.Running {
		b.finishes++
		b.usage = in.Usage
		b.entry.State = aicredit.Released
		if in.Usage != nil {
			b.entry.State, b.entry.Points = aicredit.Settled, 30
		}
	}
	return nil
}

func (b *imageBillingProbe) ImageCreditEntry(context.Context, int64, int64) (aicredit.Entry, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.entry, nil
}

func setupImageJob(t *testing.T, allowUpload bool, started, resume chan struct{}) (ImageJobs, Scope, ImageJobInput, *imageBillingProbe, *atomic.Int64) {
	t.Helper()
	db := testdb.Open(t)
	repo := NewRepository(db, testdb.IDGen(t, db, "official_platform_draft", "official_draft_asset", "official_image_job"))
	scope := Scope{TenantID: 975512, AppID: "wximage", Recheck: func(context.Context) error { return nil }}
	t.Cleanup(func() {
		for _, table := range []string{"official_image_job", "official_draft_asset", "official_platform_draft"} {
			testdb.Exec(t, db, "DELETE FROM "+table+" WHERE tenant_id=? AND appid=?", scope.TenantID, scope.AppID)
		}
	})
	var pic bytes.Buffer
	if err := png.Encode(&pic, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString(pic.Bytes())
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/images/generations":
			calls.Add(1)
			if started != nil {
				close(started)
				<-resume
			}
			_, _ = fmt.Fprintf(w, `{"data":[{"b64_json":%q}],"usage":{"generated_images":1}}`, encoded)
		case "/v1/upload":
			if !allowUpload {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			_, _ = fmt.Fprintln(w, `{"code":0,"data":{"val":19}}`)
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	client, err := gfs.New(gfs.Config{URL: server.URL, AppID: "wxcp", AppSecret: "app"})
	if err != nil {
		t.Fatal(err)
	}
	content := New(Deps{Jobs: repo, GFS: func(context.Context) (*gfs.Client, error) { return client, nil }})
	draft, err := content.CreatePlatformDraft(t.Context(), scope, []PlatformArticle{{Title: "待生成封面"}})
	if err != nil {
		t.Fatal(err)
	}
	wallet := &imageBillingProbe{}
	jobs := ImageJobs{
		Content: content, Credits: wallet,
		Model: func(context.Context) (oaedit.SelectedImageModel, error) {
			return oaedit.SelectedImageModel{ID: 3, Name: "Seedream", Model: "doubao-seedream-4-0-250828", Adapter: "seedream",
				Endpoint: server.URL + "/images/generations", Key: "test", HTTPClient: server.Client(),
				Spec: oaedit.ImageSpec{Width: 2, Height: 3}, Meter: oaedit.ImageCount}, nil
		},
	}
	points := int64(30)
	return jobs, scope, ImageJobInput{DraftID: draft.ID, ArticleID: draft.Articles[0].ID,
		Purpose: "cover", Prompt: "做一张封面", RequestID: "c18ac098-774b-45c9-a5e5-6739c9d04d95", Points: &points}, wallet, &calls
}

func waitImageJob(t *testing.T, svc ImageJobs, scope Scope, id int64) ImageJob {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		job, err := svc.Get(t.Context(), scope, id)
		if err != nil {
			t.Fatal(err)
		}
		if job.State == "succeeded" || job.State == "failed" {
			return job
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("image job did not finish")
	return ImageJob{}
}

func TestImageJobRecoversAfterClientDisconnect(t *testing.T) {
	started, resume := make(chan struct{}), make(chan struct{})
	jobs, scope, input, wallet, calls := setupImageJob(t, true, started, resume)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	quote, err := jobs.Quote(ctx, scope, input)
	if err != nil || quote.Points != 30 || !quote.Exact {
		t.Fatalf("quote=%+v err=%v", quote, err)
	}
	job, err := jobs.Start(ctx, scope, 7, input)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		close(resume)
		t.Fatal("generation did not start")
	}
	close(resume)
	done := waitImageJob(t, jobs, scope, job.ID)
	if done.State != "succeeded" || done.AssetID <= 0 || done.ChargedPoints != 30 || calls.Load() != 1 {
		t.Fatalf("job=%+v calls=%d", done, calls.Load())
	}
	items, err := jobs.List(t.Context(), scope, input.DraftID, input.ArticleID)
	if err != nil || len(items) != 1 || items[0].AssetID != done.AssetID {
		t.Fatalf("stored results %+v err=%v", items, err)
	}
	wallet.mu.Lock()
	defer wallet.mu.Unlock()
	if wallet.finishes != 1 || wallet.usage == nil || wallet.usage.OutputImages != 1 {
		t.Fatalf("settlements=%d usage=%+v", wallet.finishes, wallet.usage)
	}
}

func TestImageJobDeduplicatesAndReleasesFailedSave(t *testing.T) {
	jobs, scope, input, wallet, calls := setupImageJob(t, false, nil, nil)
	job, err := jobs.Start(t.Context(), scope, 7, input)
	if err != nil {
		t.Fatal(err)
	}
	done := waitImageJob(t, jobs, scope, job.ID)
	if done.State != "failed" || done.Failure != "图片已生成，保存失败，请重试" || done.ChargedPoints != 0 || done.AssetID != 0 {
		t.Fatalf("job=%+v", done)
	}
	duplicate, err := jobs.Start(t.Context(), scope, 7, input)
	if err != nil || duplicate.ID != job.ID || calls.Load() != 1 {
		t.Fatalf("duplicate=%+v calls=%d err=%v", duplicate, calls.Load(), err)
	}
	input.Prompt = "另一张图"
	if _, err := jobs.Start(t.Context(), scope, 7, input); !errors.Is(err, aicredit.ErrDuplicate) {
		t.Fatalf("conflicting request returned %v", err)
	}
	wallet.mu.Lock()
	defer wallet.mu.Unlock()
	if wallet.finishes != 1 || wallet.usage != nil {
		t.Fatalf("settlements=%d usage=%+v", wallet.finishes, wallet.usage)
	}
}
