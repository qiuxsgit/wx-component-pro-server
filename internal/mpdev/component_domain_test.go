package mpdev_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type snapshot = wxopen.ComponentDomains

const da, db, dc = "a.cn", "b.cn", "c.cn"

func TestComponentDomainChange(t *testing.T) {
	ctx := t.Context()
	before := snapshot{Testing: []string{da, db}, Published: []string{da, dc}}
	together := true
	for _, tt := range []struct {
		action                      string
		domains, testing, published []string
	}{
		{"add", []string{"d.cn:443", "e.cn"}, []string{da, db, "d.cn:443", "e.cn"}, []string{da, dc, "d.cn:443", "e.cn"}},
		{"delete", []string{da, db}, []string{}, []string{dc}},
		{"set", []string{da, db}, []string{da, db}, []string{da, db}},
	} {
		t.Run(tt.action, func(t *testing.T) {
			var calls []string
			wx := &fakeWx{componentDomain: func(token, kind, action string, d []string, both bool) (*snapshot, error) {
				calls = append(calls, action)
				if token != "comp-token" || kind != "server" {
					t.Fatal("wrong component credentials or kind")
				}
				if len(calls) == 1 {
					return &before, nil
				}
				if action != "get" && (!both || !slices.Equal(d, tt.domains)) {
					t.Fatal(d, both)
				}
				return &snapshot{Testing: tt.testing, Published: tt.published}, nil
			}}
			got, err := newService(t, wx, nil).ComponentDomains(ctx, "server", mpdev.ComponentDomainChange{Action: tt.action, Domains: tt.domains, IncludePublished: &together, Expected: snapshot{Testing: []string{db, da}, Published: []string{dc, da}}})
			if err != nil || !slices.Equal(calls, []string{"get", tt.action, "get"}) || !slices.Equal(got.Published, tt.published) {
				t.Fatal(got, err, calls)
			}
		})
	}
	wx := &fakeWx{componentDomain: func(_, _, action string, _ []string, _ bool) (*snapshot, error) {
		if action != "get" {
			t.Fatal("unexpected write", action)
		}
		return &before, nil
	}}
	svc := newService(t, wx, nil)
	for _, v := range []struct {
		kind     string
		d        []string
		expected snapshot
	}{
		{"server", []string{da}, snapshot{}}, {"server", []string{da}, snapshot{Testing: []string{da}, Published: before.Published}},
		{"server", []string{da}, snapshot{Testing: before.Testing, Published: []string{da}}},
		{"server", nil, before}, {"business", []string{"a.cn:443"}, before},
		{"business", []string{"https://a.cn:443/"}, before}, {"business", []string{"wss://a.cn"}, before},
	} {
		_, err := svc.ComponentDomains(ctx, v.kind, mpdev.ComponentDomainChange{Action: "set", Domains: v.d, Expected: v.expected, IncludePublished: &together})
		if err == nil {
			t.Fatal(v)
		}
	}
	for _, bad := range []string{"a.cn:0", "a.cn:65536", "a.cn:+1", "127.0.0.1", "a.cn/b", "*.a.cn", "https://a.cn/path", "https://a.cn?x", "https://user@a.cn", "a.cn?b", "a.cn;b.cn", "a..cn"} {
		_, err := svc.ComponentDomains(ctx, "server", mpdev.ComponentDomainChange{Action: "add", Domains: []string{bad}, IncludePublished: &together})
		if err == nil {
			t.Fatal(bad)
		}
	}
	for k, n := range map[string]int{"server": 1000, "business": 300} {
		d := make([]string, n)
		for i := range d {
			d[i] = fmt.Sprintf("x%d.cn", i)
		}
		_, err := svc.ComponentDomains(ctx, k, mpdev.ComponentDomainChange{Action: "add", Domains: d, IncludePublished: &together})
		if err == nil {
			t.Fatal(k)
		}
	}
}

func TestComponentDomainMixedFormats(t *testing.T) {
	for _, input := range []string{"gateway.example.cn", "https://Gateway.example.cn/"} {
		t.Run(input, func(t *testing.T) {
			both := true
			writes := 0
			wx := &fakeWx{componentDomain: func(_, kind, action string, domains []string, together bool) (*snapshot, error) {
				if action != "get" {
					writes++
					if kind != "server" || action != "add" || !together || !slices.Equal(domains, []string{"gateway.example.cn"}) {
						t.Fatal(kind, action, domains, together)
					}
					return &snapshot{}, nil
				}
				list := []string{"a.cn", "https://B.cn/", "b.cn", "wss://socket.example.cn:443"}
				if writes > 0 {
					list = append(list, "https://gateway.example.cn/")
				}
				return &snapshot{Testing: list, Published: list}, nil
			}}
			got, err := newService(t, wx, nil).ComponentDomains(t.Context(), "server", mpdev.ComponentDomainChange{
				Action: "add", Domains: []string{input}, IncludePublished: &both,
			})
			want := []string{"a.cn", "b.cn", "socket.example.cn:443", "gateway.example.cn"}
			if err != nil || writes != 1 || !slices.Equal(got.Testing, want) || !slices.Equal(got.Published, want) {
				t.Fatal(got, err, writes)
			}
		})
	}
}

func TestPublishComponentDomainsMixedFormats(t *testing.T) {
	writes := 0
	wx := &fakeWx{componentDomain: func(_, kind, action string, domains []string, both bool) (*snapshot, error) {
		if kind == "business" {
			return &snapshot{Testing: []string{"https://shop.cn/"}, Published: []string{"shop.cn"}}, nil
		}
		if action != "get" {
			writes++
			if action != "set" || !both || !slices.Equal(domains, []string{da, db}) {
				t.Fatal(action, domains, both)
			}
		}
		out := &snapshot{Testing: []string{"https://a.cn/", db}, Published: []string{da}}
		if writes > 0 {
			out.Published = []string{da, "https://b.cn"}
		}
		return out, nil
	}}
	got, err := newService(t, wx, nil).PublishComponentDomains(t.Context(), mpdev.PublishInput{
		Server:   snapshot{Testing: []string{da, db}, Published: []string{da}},
		Business: snapshot{Testing: []string{"shop.cn"}, Published: []string{"shop.cn"}},
	})
	if err != nil || writes != 1 || got.Server.Status != "published" || got.Business.Status != "unchanged" {
		t.Fatal(got, err, writes)
	}
}

func TestComponentDomainUncertain(t *testing.T) {
	for _, stage := range []string{"timeout", "read", "missing", "mismatch"} {
		writes := 0
		wx := &fakeWx{componentDomain: func(_, _, action string, _ []string, _ bool) (*snapshot, error) {
			if action != "get" {
				writes++
				if stage == "timeout" {
					return nil, context.DeadlineExceeded
				}
			}
			if writes > 0 && action == "get" {
				switch stage {
				case "read":
					return nil, errors.New("secret")
				case "missing":
					return &snapshot{}, nil
				}
			}
			return &snapshot{Testing: []string{}}, nil
		}}
		_, err := newService(t, wx, nil).ComponentDomains(t.Context(), "business", mpdev.ComponentDomainChange{Action: "add", Domains: []string{da}, IncludePublished: new(bool)})
		if !errors.Is(err, mpdev.ErrDomainUnknown) || writes != 1 || strings.Contains(err.Error(), "secret") {
			t.Fatal(stage, writes, err)
		}
	}
}

func TestComponentDomainLock(t *testing.T) {
	var svc *mpdev.Service
	wx := &fakeWx{componentDomain: func(_, kind, _ string, _ []string, _ bool) (*snapshot, error) {
		if kind != "server" {
			t.Fatal("lock bypassed")
		}
		for _, action := range []string{"get", "add"} {
			_, err := svc.ComponentDomains(t.Context(), "business", mpdev.ComponentDomainChange{Action: action, Domains: []string{da}, IncludePublished: new(bool)})
			mustErrIs(t, err, mpdev.ErrDomainBusy)
		}
		return &snapshot{}, nil
	}}
	svc = newService(t, wx, nil)
	_, err := svc.ComponentDomains(t.Context(), "server", mpdev.ComponentDomainChange{Action: "get"})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPublishComponentDomains(t *testing.T) {
	initial := snapshot{Testing: []string{da, db}, Published: []string{da, dc}}
	current := map[string]snapshot{"server": initial, "business": initial}
	var calls []string
	fail := true
	wx := &fakeWx{componentDomain: func(_, k, a string, d []string, b bool) (*snapshot, error) {
		calls = append(calls, k+" "+a)
		v := current[k]
		if a != "get" {
			if a != "set" || !b || !slices.Equal(d, v.Testing) {
				t.Fatal(k, a, d, b)
			}
			if k == "business" && fail {
				return &snapshot{Invalid: []string{db}}, &wxopen.APIError{ErrCode: 1234, ErrMsg: "bad"}
			}
			v.Published = d
			current[k] = v
		}
		return &v, nil
	}}
	svc := newService(t, wx, nil)
	for _, bad := range []snapshot{{Testing: []string{da}, Published: initial.Published}, {Testing: initial.Testing}, {Testing: []string{}, Published: initial.Published}} {
		current["business"] = bad
		in := mpdev.PublishInput{Server: initial, Business: initial}
		if len(bad.Testing) == 0 {
			in.Business = bad
		}
		_, err := svc.PublishComponentDomains(t.Context(), in)
		if err == nil || strings.Contains(strings.Join(calls, ","), "set") {
			t.Fatal(err, calls)
		}
	}
	current["business"] = initial
	calls = nil
	got, err := svc.PublishComponentDomains(t.Context(), mpdev.PublishInput{Server: initial, Business: initial})
	if err != nil || got.Server.Status != "published" || got.Business.Status != "failed" || !strings.Contains(got.Business.Message, "1234") || !strings.Contains(got.Business.Message, db) || !slices.Equal(calls, []string{"server get", "business get", "server set", "server get", "business set"}) {
		t.Fatal(got, err, calls)
	}
	calls = nil
	fail = false
	got, err = svc.PublishComponentDomains(t.Context(), mpdev.PublishInput{Server: current["server"], Business: initial})
	if err != nil || got.Server.Status != "unchanged" || got.Business.Status != "published" || slices.Contains(calls, "server set") {
		t.Fatal(got, err, calls)
	}
}

func TestPublishComponentDomainsStopsOnTimeout(t *testing.T) {
	initial := snapshot{Testing: []string{da}, Published: []string{}}
	writes := 0
	wx := &fakeWx{componentDomain: func(_, kind, action string, _ []string, _ bool) (*snapshot, error) {
		if action == "get" {
			return &initial, nil
		}
		writes++
		if kind != "server" {
			t.Fatal(kind)
		}
		return nil, context.DeadlineExceeded
	}}
	got, err := newService(t, wx, nil).PublishComponentDomains(t.Context(), mpdev.PublishInput{Server: initial, Business: initial})
	if err != nil || writes != 1 || got.Server.Status != "unknown" || got.Server.Snapshot != nil || got.Business.Status != "not_run" {
		t.Fatal(got, err, writes)
	}
}

func TestPublishComponentDomainsBoth(t *testing.T) {
	initial := snapshot{Testing: []string{da}, Published: []string{}}
	var writes []string
	wx := &fakeWx{componentDomain: func(_, kind, action string, _ []string, _ bool) (*snapshot, error) {
		if action == "set" {
			writes = append(writes, kind)
		}
		if slices.Contains(writes, kind) {
			return &snapshot{Testing: []string{da}, Published: []string{da}}, nil
		}
		return &initial, nil
	}}
	got, err := newService(t, wx, nil).PublishComponentDomains(t.Context(), mpdev.PublishInput{Server: initial, Business: initial})
	if err != nil || !slices.Equal(writes, []string{"server", "business"}) || got.Server.Status != "published" || got.Business.Status != "published" {
		t.Fatal(got, err, writes)
	}
}

func TestComponentDomainRedactsInvalidItems(t *testing.T) {
	wx := &fakeWx{componentDomain: func(token, _, action string, _ []string, _ bool) (*snapshot, error) {
		if action == "get" {
			return &snapshot{Testing: []string{}}, nil
		}
		return &snapshot{Invalid: []string{da, token}}, nil
	}}
	got, err := newService(t, wx, nil).ComponentDomains(t.Context(), "business", mpdev.ComponentDomainChange{Action: "add", Domains: []string{da}, IncludePublished: new(bool)})
	if !errors.Is(err, mpdev.ErrDomainUnknown) || strings.Contains(err.Error(), "comp-token") || slices.Contains(got.Invalid, "comp-token") {
		t.Fatal("invalid items exposed credential")
	}
}

func TestComponentDomainInvalidItemsOnReadFailure(t *testing.T) {
	written := false
	wx := &fakeWx{componentDomain: func(token, _, action string, _ []string, _ bool) (*snapshot, error) {
		if action != "get" {
			written = true
			return &snapshot{Invalid: []string{da, token}}, nil
		}
		if written {
			return nil, &wxopen.APIError{ErrCode: 1234, ErrMsg: "read failed " + token}
		}
		return &snapshot{Testing: []string{}}, nil
	}}
	got, err := newService(t, wx, nil).ComponentDomains(t.Context(), "business", mpdev.ComponentDomainChange{Action: "add", Domains: []string{da}, IncludePublished: new(bool)})
	if got != nil || !errors.Is(err, mpdev.ErrDomainUnknown) {
		t.Fatal("expected unknown outcome without readback")
	}
	msg := err.Error()
	if !strings.Contains(msg, da) || !strings.Contains(msg, "1234") || !strings.Contains(msg, "回读失败") || strings.Contains(msg, "comp-token") {
		t.Fatal("expected invalid domain and read failure without credentials")
	}
}
