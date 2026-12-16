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
	if p.verified(l) {
		t.Fatal("matched pre-existing ID")
	}
	for _, id := range []wxopen.OfficialID{"2", "3"} {
		m.MenuID = id
		l.ConditionalMenu = append(l.ConditionalMenu, m)
	}
	if p.verified(l) {
		t.Fatal("ambiguous match")
	}
	l.ConditionalMenu = l.ConditionalMenu[:2]
	if !p.verified(l) || p.NewID != "2" {
		t.Fatal("missing unique match")
	}
	p = Pending{Action: "publish", Before: []wxopen.OfficialID{"1"}, Draft: &Draft{Kind: KindDefault, Button: m.Button}}
	l = Live{MenuList: wxopen.MenuList{Menu: &wxopen.Menu{Button: m.Button}}}
	if p.verified(l) {
		t.Fatal("missing conditional after default published")
	}
}
