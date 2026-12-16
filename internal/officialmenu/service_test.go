package officialmenu

import (
	"context"
	"encoding/json"
	"errors"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/officialcontent"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
	"net/http"
	"net/http/httptest"
	"testing"
)

type memory struct {
	state  State
	tenant int64
}

func (m *memory) read(_ context.Context, q Scope) (State, error) {
	b, _ := json.Marshal(m.state)
	var st State
	if err := json.Unmarshal(b, &st); err != nil {
		return State{}, err
	}
	if m.tenant != q.TenantID {
		st.Drafts = nil
		if st.Pending != nil {
			st.Pending = &Pending{ID: st.Pending.ID, Transferred: true}
		}
	}
	return st, nil
}
func (m *memory) update(ctx context.Context, q Scope, f func(*State) error) (State, error) {
	st, err := m.read(ctx, q)
	if err != nil {
		return State{}, err
	}
	if err = f(&st); err != nil {
		return State{}, err
	}
	m.state = st
	m.tenant = q.TenantID
	return st, nil
}

type profile struct{ authorizer.Profile }

func (p *profile) GetProfile(context.Context, string) (*authorizer.Profile, error) {
	return &p.Profile, nil
}
func (p *profile) Token(context.Context, string) (string, error) { return "test", nil }
func (p *profile) Invalidate(context.Context, string) error      { return nil }
func setup(t *testing.T, handler http.HandlerFunc) (*Service, Scope, *profile) {
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	p := &profile{authorizer.Profile{AccountType: 1, AuthStatus: authorizer.AuthStatusAuthorized, FuncIDs: []int{15}}}
	c := cache.NewLocal()
	s := New(nil, idgen.New(c, 1, 1), officialcontent.New(officialcontent.Deps{Profiles: p, Tokens: p, Cache: c, Wx: wxopen.NewClient(wxopen.WithBaseURL(srv.URL))}))
	s.store = &memory{}
	return s, Scope{TenantID: 1, AppID: "test", Actor: "operator"}, p
}
func TestDraftConflict(t *testing.T) {
	s, q, _ := setup(t, nil)
	ctx := t.Context()
	d := Draft{Kind: KindDefault, Name: "默认", MenuID: "bad", PublishedVersion: 9}
	st, err := s.Save(ctx, q, d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save(ctx, q, d); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	d = st.Drafts[0]
	if d.MenuID != "" || d.PublishedVersion != 0 {
		t.Fatal(d)
	}
	if _, err := s.Save(ctx, q, d); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save(ctx, q, d); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if _, err := s.Discard(ctx, q, Operation{ID: d.ID, Version: d.Version}); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	q.TenantID++
	d.Version++
	if _, err := s.Save(ctx, q, d); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
}
func TestMenuPublish(t *testing.T) {
	button := []wxopen.MenuButton{{Type: "click", Name: "按钮", Key: "key"}}
	old := wxopen.Menu{Button: button, MatchRule: &wxopen.MenuRule{ClientPlatformType: "1"}, MenuID: "123"}
	list := wxopen.MenuList{Menu: &wxopen.Menu{Button: button}, ConditionalMenu: []wxopen.Menu{old}}
	calls, adds := 0, 0
	fail := true
	s, q, p := setup(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch r.URL.Path {
		case "/cgi-bin/menu/get":
			if list.Menu == nil {
				_, _ = w.Write([]byte(`{"errcode":46003}`))
				return
			}
			_ = json.NewEncoder(w).Encode(list)
			return
		case "/cgi-bin/get_current_selfmenu_info":
			_, _ = w.Write([]byte(`{"is_menu_open":0}`))
			return
		case "/cgi-bin/menu/addconditional":
			adds++
			next := old
			next.MenuID = "456"
			list.ConditionalMenu = append(list.ConditionalMenu, next)
			_, _ = w.Write([]byte(`{"menuid":"456"}`))
			return
		case "/cgi-bin/menu/delconditional":
			var data struct {
				MenuID wxopen.OfficialID `json:"menuid"`
			}
			if err := json.NewDecoder(r.Body).Decode(&data); err != nil || data.MenuID != "123" {
				t.Errorf("wrong target %+v", data)
			}
			if fail {
				panic(http.ErrAbortHandler)
			}
			list.ConditionalMenu = list.ConditionalMenu[1:]
		case "/cgi-bin/menu/delete":
			list = wxopen.MenuList{}
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"errcode":0}`))
	})
	ctx := t.Context()
	p.FuncIDs = nil
	if _, err := s.Live(ctx, q); !errors.Is(err, officialcontent.ErrPermission) || calls != 0 {
		t.Fatal(err, calls)
	}
	p.FuncIDs = []int{15}
	revision := func() string {
		live, err := s.Live(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		return live.Revision
	}
	in := Operation{Name: "方案", Kind: KindConditional, Revision: revision(), MenuID: "123"}
	st, err := s.Import(ctx, q, in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Import(ctx, q, in); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	op := Operation{ID: st.Drafts[0].ID, Version: 1, Revision: "stale"}
	if _, err = s.Publish(ctx, q, op); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	op.Revision = revision()
	if _, err = s.Publish(ctx, q, op); !errors.Is(err, ErrConflict) || adds != 0 {
		t.Fatal("resubmitted published draft", err)
	}
	d := st.Drafts[0]
	d.Name = "方案 2"
	if _, err = s.Save(ctx, q, d); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Publish(ctx, q, op); !errors.Is(err, ErrConflict) || adds != 0 {
		t.Fatal("published stale draft", err)
	}
	op.Version++
	before := list
	list = wxopen.MenuList{}
	op.Revision = revision()
	op.Action = "create"
	if _, err = s.Publish(ctx, q, op); err == nil || adds != 0 {
		t.Fatal(err)
	}
	list.Menu = before.Menu
	op.Action = ""
	op.Revision = revision()
	if _, err = s.Publish(ctx, q, op); err == nil || adds != 0 {
		t.Fatal(err)
	}
	list = before
	op.Revision = revision()
	if _, err = s.Publish(ctx, q, op); !errors.Is(err, ErrPending) {
		t.Fatal(err)
	}
	st, err = s.Drafts(ctx, q)
	if err != nil || st.Pending == nil || st.Pending.NewID != "456" {
		t.Fatal(st, err)
	}
	list.ConditionalMenu[1].Button = []wxopen.MenuButton{{Type: "click", Name: "已变更", Key: "changed"}}
	op.Revision = revision()
	if _, err = s.Publish(ctx, q, op); !errors.Is(err, ErrPending) || adds != 1 {
		t.Fatal(err, adds)
	}
	op.PendingID = st.Pending.ID
	op.Action = "release"
	if _, err = s.Resolve(ctx, q, op); err == nil {
		t.Fatal("both versions still live")
	}
	fail = false
	op.Action = "cleanup"
	st, err = s.Resolve(ctx, q, op)
	if err != nil || st.Pending != nil || st.Drafts[0].MenuID != "456" {
		t.Fatal(st, err)
	}
	if _, err = s.Remove(ctx, q, Operation{Action: "clear", Revision: revision()}); err != nil {
		t.Fatal(err)
	}
	st, err = s.Drafts(ctx, q)
	if err != nil || len(st.Drafts) != 1 || st.Drafts[0].MenuID != "" || st.Drafts[0].PublishedVersion != op.Version {
		t.Fatal(st, err)
	}
}

func TestRemoveSingleMenu(t *testing.T) {
	const menu = `{"button":[{"name":"入口","type":"click","key":"home"}],"menuid":"123","matchrule":{"tag_id":"1"}}`
	live := `{"menu":{"button":[{"name":"入口","type":"click","key":"home"}]},"conditionalmenu":[` + menu + `]}`
	s, q, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cgi-bin/menu/get":
			_, _ = w.Write([]byte(live))
		case "/cgi-bin/menu/delconditional":
			live = `{"menu":{"button":[{"name":"入口","type":"click","key":"home"}]}}`
			_, _ = w.Write([]byte(`{"errcode":0}`))
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	})
	ctx := t.Context()
	l, err := s.Live(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	op := Operation{Action: "delete", Kind: KindConditional, Name: "方案", Revision: l.Revision, MenuID: "123"}
	if _, err = s.Import(ctx, q, op); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Remove(ctx, q, op); err != nil {
		t.Fatal(err)
	}
	st, err := s.Drafts(ctx, q)
	if err != nil || len(st.Drafts) != 1 || st.Drafts[0].MenuID != "" || st.Drafts[0].PublishedVersion != 1 {
		t.Fatal(st, err)
	}
}
