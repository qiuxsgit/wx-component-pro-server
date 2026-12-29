package openaccount

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type fixture struct {
	identityStore
	scope             Scope
	b                 binding
	seq, creates      int
	target            string
	readErr, writeErr error
	late              bool
}

func (f *fixture) load(_ context.Context, id string) (Scope, binding, bool, error) {
	return f.scope, f.b, true, nil
}
func (f *fixture) save(_ context.Context, sc Scope, prev, next binding, group groupInfo) (binding, error) {
	if sc != f.scope || prev != f.b {
		return binding{}, ErrChanged
	}
	if next.BindingID == "" {
		f.seq++
		next.BindingID = strconv.Itoa(f.seq)
	}
	f.b = next
	return next, nil
}
func (f *fixture) Token(context.Context, string) (string, error) { return "token", nil }
func (f *fixture) GetOpenAccount(context.Context, string, string) (string, error) {
	return f.target, f.readErr
}
func (f *fixture) CreateOpenAccount(context.Context, string, string) (string, error) {
	f.creates++
	f.target = "C"
	f.readErr = context.DeadlineExceeded
	return "C", f.writeErr
}
func (f *fixture) BindOpenAccount(_ context.Context, _, _, id string) error {
	f.target = id
	if f.late {
		f.scope.Ownership = "new"
	}
	return f.writeErr
}
func (f *fixture) UnbindOpenAccount(context.Context, string, string, string) error {
	if f.writeErr == nil {
		f.target = ""
	}
	return f.writeErr
}

func TestOpenAccountAuditBefore(t *testing.T) {
	sc := Scope{1, "wxApp", "100"}
	f := &fixture{scope: sc, target: "A", seq: 1, b: binding{Snapshot: Snapshot{State: "unbound", BindingID: "1"}}}
	s := NewService(f, cache.NewLocal(), f, f)
	var before Snapshot
	got, err := s.Apply(t.Context(), sc, Change{Action: "unbind", OpenAppID: "A", ConfirmAppID: sc.AppID, AuditBefore: &before})
	if err != nil || before.State != "bound" || before.OpenAppID != "A" || got.State != "unbound" || got.OpenAppID != "" {
		t.Fatal(before, got, err)
	}
}

func TestOpenAccountRecovery(t *testing.T) {
	sc := Scope{1, "wxApp", "100"}
	f := &fixture{scope: sc, target: "A"}
	s := NewService(f, cache.NewLocal(), f, f)
	apply := func(in Change, want error) Snapshot {
		t.Helper()
		got, err := s.Apply(t.Context(), sc, in)
		if !errors.Is(err, want) {
			t.Fatalf("%s got %+v, %v want %v", in.Action, got, err, want)
		}
		return got
	}
	refresh := Change{Action: "refresh"}
	a := apply(refresh, nil)
	if a.State != "bound" || a.BindingID == "" || a != apply(refresh, nil) {
		t.Fatal(a)
	}
	f.readErr = context.DeadlineExceeded
	apply(refresh, ErrUpstream)
	if got, err := s.Current(t.Context(), sc); got != a || err != nil || !f.b.failed {
		t.Fatal(got, err)
	}
	f.readErr = nil
	f.target = ""
	u := apply(refresh, nil)
	if u.State != "unbound" || u.BindingID == a.BindingID || u.BindingID == "" {
		t.Fatal(u)
	}
	f.target = "A"
	b := apply(refresh, nil)
	if b.BindingID == a.BindingID {
		t.Fatal("revived A")
	}
	unbind := Change{Action: "unbind", OpenAppID: "A", ConfirmAppID: sc.AppID}
	f.writeErr = &wxopen.APIError{ErrCode: 89003}
	if got := apply(unbind, f.writeErr); got != b {
		t.Fatal(got)
	}
	f.writeErr = context.DeadlineExceeded
	lost := apply(unbind, ErrUpstream)
	if lost.BindingID == b.BindingID || lost != apply(refresh, nil) {
		t.Fatal(lost)
	}
	for _, code := range []int{-1, 99999} {
		f.writeErr = &wxopen.APIError{ErrCode: code}
		next := apply(unbind, ErrUpstream)
		if next.OpenAppID != "A" || next.BindingID == lost.BindingID || next != apply(refresh, nil) {
			t.Fatalf("uncertain unbind %d: before %+v after %+v", code, lost, next)
		}
		lost = next
	}
	f.target = ""
	create := Change{Action: "create", Name: "会员"}
	f.writeErr = nil
	if got := apply(create, nil); got.State != "pending" || got.OpenAppID != "C" {
		t.Fatal(got)
	}
	f.readErr = nil
	if got := apply(create, ErrChanged); got.OpenAppID != "C" || f.creates != 1 {
		t.Fatal(got, f.creates)
	}
	f.target = ""
	f.late = true
	apply(Change{Action: "bind", OpenAppID: "D"}, ErrChanged)
	if f.b.State != "pending" || f.b.OpenAppID != "D" {
		t.Fatal("late commit")
	}
}

func TestOpenAccountGuards(t *testing.T) {
	sc := Scope{1, "wxApp", "100"}
	f := &fixture{scope: sc, target: "A"}
	locks := cache.NewLocal()
	s := NewService(f, locks, f, f)
	for _, tc := range []struct {
		in   Change
		want error
	}{
		{Change{Action: "unbind", OpenAppID: "A", ConfirmAppID: "wxapp"}, ErrInvalid},
		{Change{Action: "unbind", OpenAppID: "a", ConfirmAppID: "wxApp"}, ErrChanged},
		{Change{Action: "bind", OpenAppID: "B"}, ErrChanged},
		{Change{Action: "create"}, ErrChanged},
		{Change{Action: "bind", OpenAppID: "A"}, nil},
	} {
		if _, err := s.Apply(t.Context(), sc, tc.in); !errors.Is(err, tc.want) || f.target != "A" || f.creates != 0 {
			t.Fatal(tc, err)
		}
	}
	if ok, err := locks.SetNX(t.Context(), "wxcp:open-account:wxApp", "other", time.Minute); err != nil || !ok {
		t.Fatal(err)
	}
	if _, err := s.Apply(t.Context(), sc, Change{Action: "refresh"}); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
}
