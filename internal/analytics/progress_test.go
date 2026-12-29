package analytics

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type orderedTokens struct{ entered, release chan string }

func (t orderedTokens) Token(ctx context.Context, id string) (string, error) {
	t.entered <- id
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-t.release:
		return id, nil
	}
}
func TestSerialSyncAndSharedLease(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tokens := orderedTokens{make(chan string, 4), make(chan string, 4)}
	defer close(tokens.release)
	store := &fakeStore{accounts: []Account{{TenantID: 1, AppID: "one", Type: 2}, {TenantID: 1, AppID: "two", Type: 2}}}
	mc := cache.NewLocal()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, `{"total_num":0,"list":[]}`) }))
	defer upstream.Close()
	s := Service{Store: store, Cache: mc, Tokens: tokens, Client: wxopen.NewClient(wxopen.WithBaseURL(upstream.URL))}
	f := Filter{Access: Access{MP: true, Ads: true}, TenantID: 1, Owner: true}
	r, err := s.Query(ctx, f, "sync")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-tokens.entered:
		if id != "one" {
			t.Fatal(id)
		}
	case <-time.After(time.Second):
		t.Fatal("did not start")
	}
	other := s
	if _, err := other.Query(ctx, f, "sync"); !errors.Is(err, ErrSyncBusy) {
		t.Fatal("overlapping manual", err)
	}
	if err := other.sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if len(tokens.entered) != 0 {
		t.Fatal("concurrent fetch")
	}
	tokens.release <- "one"
	var finished []string
	for e := range r.Events {
		if e.Type == "account" && e.AppID == "two" {
			tokens.release <- "two"
		}
		if e.Type == "account_done" {
			finished = append(finished, e.AppID)
		}
		if e.Type == "done" && e.Completed != 2 {
			t.Fatalf("%+v", e)
		}
	}
	if !slices.Equal(finished, []string{"one", "two"}) {
		t.Fatal(finished)
	}
	if _, ok, _ := mc.Get(ctx, batchKey); ok {
		t.Fatal("lock leaked")
	}
}
func TestDisconnectDoesNotReleaseWorkerEarly(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	tokens := orderedTokens{make(chan string, 2), make(chan string, 2)}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, `{"total_num":0,"list":[]}`) }))
	defer upstream.Close()
	s := Service{Cache: cache.NewLocal(), Tokens: tokens, Client: wxopen.NewClient(wxopen.WithBaseURL(upstream.URL)), Store: &fakeStore{accounts: []Account{{Type: 2, AppID: "A"}, {Type: 2, AppID: "B"}}}}
	f := Filter{Owner: true, Access: Access{MP: true, Ads: true}}
	result, err := s.Query(ctx, f, "sync")
	if err != nil {
		t.Fatal(err)
	}
	<-tokens.entered
	cancel()
	if _, err := s.Query(t.Context(), f, "sync"); !errors.Is(err, ErrSyncBusy) {
		t.Fatal("duplicate after disconnect", err)
	}
	tokens.release <- "A"
	select {
	case id := <-tokens.entered:
		if id != "B" {
			t.Fatal(id)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("batch stalled after disconnect")
	}
	tokens.release <- "B"
	for range result.Events {
	}
	if _, ok, _ := s.Cache.Get(t.Context(), batchKey); ok {
		t.Fatal("not released")
	}
}

func TestTemporaryErrorsDoNotSkipOlderDays(t *testing.T) {
	f := Filter{Days: 7, End: "2026-01-10"}
	a := Account{TenantID: 1, AppID: "one", Type: 2, FuncIDs: []int{18}}
	for i := range 60 {
		for _, k := range []string{"mp", "sources", "retention", "pages"} {
			if k == "mp" && i < 3 {
				continue
			}
			a.Days = append(a.Days, Day{Kind: k, Date: f.date(-i), State: "ok"})
		}
	}
	var mu sync.Mutex
	var calls []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/datacube/getweanalysisappiddailyvisittrend" {
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			date := body["begin_date"]
			mu.Lock()
			calls = append(calls, date)
			mu.Unlock()
			if date == "20260109" {
				_, _ = io.WriteString(w, `{"errcode":61504}`)
				return
			}
			_, _ = io.WriteString(w, `{"list":[{"ref_date":"`+date+`","visit_uv":8}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"total_num":0,"list":[]}`)
	}))
	defer upstream.Close()
	store := &fakeStore{}
	s := Service{Store: store, Tokens: testTokens{}, Client: wxopen.NewClient(wxopen.WithBaseURL(upstream.URL))}
	if err := s.collect(t.Context(), a, f, false, true, nil); err == nil {
		t.Fatal("missing day reported as complete")
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(calls, []string{"20260110", "20260109", "20260109", "20260108"}) {
		t.Fatal(calls)
	}
}
