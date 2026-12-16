package officialmenu

import (
	"errors"
	"net/http"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func TestMenuUnknownResult(t *testing.T) {
	const button = `"button":[{"name":"入口","type":"click","key":"home"}]`
	const menu = `{"menu":{` + button + `}}`
	const manual = `{"is_menu_open":1,"selfmenu_info":{"button":[{"name":"手工","value":"x"}]}}`
	live := `{"errcode":46003}`
	reject := true
	s, q, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cgi-bin/menu/get":
			_, _ = w.Write([]byte(live))
		case "/cgi-bin/get_current_selfmenu_info":
			_, _ = w.Write([]byte(manual))
		case "/cgi-bin/menu/create":
			if reject {
				_, _ = w.Write([]byte(`{"errcode":40018,"errmsg":"invalid button"}`))
				return
			}
			panic(http.ErrAbortHandler)
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	})
	ctx := t.Context()
	l, err := s.Live(ctx, q)
	if err != nil || l.Manual == nil || l.Menu != nil {
		t.Fatal(l, err)
	}
	if _, err = s.Import(ctx, q, Operation{Kind: KindDefault, Revision: l.Revision}); !errors.Is(err, ErrInvalidDraft) {
		t.Fatal(err)
	}
	st, err := s.Save(ctx, q, Draft{Name: "默认", Kind: KindDefault, Button: []wxopen.MenuButton{{Name: "入口", Type: "click", Key: "home"}}})
	if err != nil {
		t.Fatal(err)
	}
	op := Operation{ID: st.Drafts[0].ID, Version: 1, Revision: l.Revision}
	var api *wxopen.APIError
	if _, err = s.Publish(ctx, q, op); !errors.As(err, &api) {
		t.Fatal(err)
	}
	reject = false
	for _, action := range []string{"release", "verify"} {
		if _, err = s.Publish(ctx, q, op); !errors.Is(err, ErrPending) {
			t.Fatal(err)
		}
		st, err = s.Drafts(ctx, q)
		if err != nil || st.Pending == nil {
			t.Fatal(st, err)
		}
		if _, err = s.Discard(ctx, q, op); !errors.Is(err, ErrPending) {
			t.Fatal(err)
		}
		if action == "verify" {
			live = menu
		}
		l, err = s.Live(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		resolution := Operation{Action: action, Revision: l.Revision, PendingID: st.Pending.ID + 1}
		if _, err = s.Resolve(ctx, q, resolution); !errors.Is(err, ErrConflict) {
			t.Fatal(err)
		}
		resolution.PendingID--
		st, err = s.Resolve(ctx, q, resolution)
		if err != nil || st.Pending != nil {
			t.Fatal(st, err)
		}
	}
	if st.Drafts[0].PublishedVersion != 1 {
		t.Fatal(st)
	}
}

func TestVerifyRecoveredMenu(t *testing.T) {
	m := wxopen.Menu{MenuID: "1", Button: []wxopen.MenuButton{{Name: "入口", Type: "click", Key: "home"}}, MatchRule: &wxopen.MenuRule{TagID: "1"}}
	p := Pending{Action: "publish", Before: []wxopen.OfficialID{"1"}, Draft: &Draft{Kind: KindConditional, Button: m.Button, MatchRule: m.MatchRule}}
	l := Live{MenuList: wxopen.MenuList{ConditionalMenu: []wxopen.Menu{m}}}
	if p.verified(l, false) {
		t.Fatal("matched pre-existing ID")
	}
	for _, id := range []wxopen.OfficialID{"2", "3"} {
		m.MenuID = id
		l.ConditionalMenu = append(l.ConditionalMenu, m)
	}
	if p.verified(l, false) {
		t.Fatal("ambiguous match")
	}
	l.ConditionalMenu = l.ConditionalMenu[:2]
	if !p.verified(l, false) || p.NewID != "2" {
		t.Fatal("missing unique match")
	}
	l.ConditionalMenu[1].Unsupported = true
	if p.verified(l, false) || !p.verified(l, true) {
		t.Fatal("known unsupported ID needs manual verification")
	}
	p.NewID = ""
	if p.verified(l, true) {
		t.Fatal("lost response must require matching content")
	}
	p = Pending{Action: "publish", Before: []wxopen.OfficialID{"1"}, Draft: &Draft{Kind: KindDefault, Button: m.Button}}
	l = Live{MenuList: wxopen.MenuList{Menu: &wxopen.Menu{Button: m.Button}}}
	if p.verified(l, false) {
		t.Fatal("missing conditional after default published")
	}
}

func TestResolveMissingConditional(t *testing.T) {
	const button = `"button":[{"name":"入口","type":"click","key":"home"}]`
	const kept = `{"menuid":"2","matchrule":{"tag_id":"2"},` + button + `}`
	const lost = `{"menuid":"1","matchrule":{"tag_id":"1"},` + button + `}`
	creates := 0
	s, q, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cgi-bin/menu/get":
			menus := kept
			if creates == 0 {
				menus += "," + lost
			}
			_, _ = w.Write([]byte(`{"menu":{"menuid":"3",` + button + `},"conditionalmenu":[` + menus + `]}`))
		case "/cgi-bin/menu/create":
			creates++
			_, _ = w.Write([]byte(`{"errcode":0}`))
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	})
	ctx := t.Context()
	rev := func() string {
		l, err := s.Live(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		return l.Revision
	}
	st, err := s.Save(ctx, q, Draft{Name: "默认", Kind: KindDefault, Button: []wxopen.MenuButton{{Name: "入口", Type: "click", Key: "home"}}})
	if err != nil {
		t.Fatal(err)
	}
	op := Operation{ID: st.Drafts[0].ID, Version: 1, Revision: rev()}
	for _, id := range []wxopen.OfficialID{"1", "2"} {
		if _, err = s.Import(ctx, q, Operation{Name: string(id), Kind: KindConditional, MenuID: id, Revision: op.Revision}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = s.Publish(ctx, q, op); !errors.Is(err, ErrPending) {
		t.Fatal(err)
	}
	st, err = s.Drafts(ctx, q)
	if err != nil || st.Pending == nil || st.Drafts[1].MenuID != "1" {
		t.Fatal(st, err)
	}
	resolution := Operation{PendingID: st.Pending.ID, Revision: rev(), Action: "release"}
	if _, err = s.Resolve(ctx, q, resolution); !errors.Is(err, ErrPending) {
		t.Fatal("released effective publication", err)
	}
	resolution.Action = "verify"
	st, err = s.Resolve(ctx, q, resolution)
	if err != nil || st.Pending != nil || st.Drafts[0].MenuID != "3" || st.Drafts[0].PublishedVersion != 1 || st.Drafts[1].MenuID != "" || st.Drafts[1].PublishedVersion != 1 || st.Drafts[2].MenuID != "2" || st.Drafts[2].PublishedVersion != 1 {
		t.Fatal(st, err)
	}
	op.Revision = resolution.Revision
	if _, err = s.Publish(ctx, q, op); !errors.Is(err, ErrConflict) || creates != 1 {
		t.Fatal(err, creates)
	}
}
