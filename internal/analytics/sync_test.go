package analytics

import (
	"context"
	"testing"
	"time"
)

func TestSyncWindows(t *testing.T) {
	f := Filter{End: "2026-12-28"}
	if got := windows(f, "mp", nil, false); len(got) != 60 || got[0].end != "2026-12-28" || got[59].begin != "2026-10-30" {
		t.Fatalf("first binding: %+v", got)
	}
	var days []Day
	for i := range 60 {
		days = append(days, Day{Kind: "mp", Date: f.date(-i), State: "ok"})
	}
	days[5].State = "delayed"
	if got := windows(f, "mp", days, false); len(got) != 1 || got[0].begin != "2026-12-23" {
		t.Fatal(got)
	}
	if len(windows(f, "mp", days, true)) != 60 {
		t.Fatal("new authorization requires backfill")
	}
	if len(windows(f, "portrait", nil, true)) != 1 {
		t.Fatal("portrait only accepts yesterday")
	}
}

type fakeStore struct {
	accounts []Account
	Store
	read  []string
	saved []Day
}

func (s *fakeStore) Accounts(context.Context, Filter) ([]Account, error) {
	return append([]Account{}, s.accounts...), nil
}
func (s *fakeStore) Read(_ context.Context, _ []Account, kinds []string, _, _ string) error {
	s.read = kinds
	return nil
}
func (s *fakeStore) Save(_ context.Context, _ Account, d Day) error {
	s.saved = append(s.saved, d)
	return nil
}
func TestScopeRead(t *testing.T) {
	store := &fakeStore{accounts: []Account{{Type: 2, AppID: "wx", Binding: "1", FuncIDs: []int{18, 135}, Authorized: time.Now()}}}
	s := Service{Store: store}
	f := Filter{AppID: "wx", Access: Access{Ads: true}}
	if _, err := s.Query(t.Context(), f, "ads/insights"); err != nil || len(store.read) != 1 || store.read[0] != "ads" {
		t.Fatal(err, store.read)
	}
	if _, err := s.Query(t.Context(), f, "ads/efficiency"); err == nil {
		t.Fatal("linked data without access")
	}
	f.Metric = "mp_visit_pv"
	if _, err := s.Query(t.Context(), f, "ads/trend"); err == nil {
		t.Fatal("wrong kind")
	}
}
