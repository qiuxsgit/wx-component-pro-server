package officialmenu

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/officialcontent"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

var (
	ErrConflict = errors.New("草稿、绑定或线上菜单已变化，请刷新后重新确认")
	ErrPending  = errors.New("微信操作结果待核对，请刷新后核对")
)

type Service struct {
	store   storage
	ids     *idgen.Generator
	content *officialcontent.Service
}

func New(db *sql.DB, ids *idgen.Generator, content *officialcontent.Service) *Service {
	return &Service{repository{db, ids}, ids, content}
}

type Scope struct {
	TenantID     int64
	AppID, Actor string
	Recheck      func(context.Context) error
}
type Operation struct {
	ID        int64             `json:"id,string,omitempty"`
	Version   int64             `json:"version"`
	PendingID int64             `json:"pending_id,string,omitempty"`
	Name      string            `json:"name"`
	Kind      string            `json:"kind"`
	Action    string            `json:"action"`
	Revision  string            `json:"revision"`
	MenuID    wxopen.OfficialID `json:"menuid"`
}
type State struct {
	Drafts  []Draft  `json:"drafts"`
	Pending *Pending `json:"pending,omitempty"`
}
type Live struct {
	wxopen.MenuList
	Manual   json.RawMessage `json:"manual,omitempty"`
	Revision string          `json:"revision"`
}

func (s *Service) Drafts(ctx context.Context, q Scope) (State, error) { return s.store.read(ctx, q) }
func (s *Service) token(ctx context.Context, q Scope, tags bool) (string, error) {
	p, err := s.content.Profiles.GetProfile(ctx, q.AppID)
	if err != nil {
		return "", err
	}
	if p.AccountType != 1 {
		return "", officialcontent.ErrAccountType
	}
	if p.AuthStatus != authorizer.AuthStatusAuthorized {
		return "", officialcontent.ErrReauthorize
	}
	allowed := slices.Contains(p.FuncIDs, 15)
	if tags {
		allowed = slices.Contains(p.FuncIDs, 2) || slices.Contains(p.FuncIDs, 100)
	}
	if !allowed {
		return "", officialcontent.ErrPermission
	}
	return s.content.Tokens.Token(ctx, q.AppID)
}
func (s *Service) Tags(ctx context.Context, q Scope) ([]wxopen.MenuTag, error) {
	token, err := s.token(ctx, q, true)
	if err != nil {
		return nil, err
	}
	return s.content.Wx.MenuTags(ctx, token)
}
func (s *Service) Match(ctx context.Context, q Scope, userID string) ([]wxopen.MenuButton, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, fmt.Errorf("%w：请填写粉丝 OpenID", ErrInvalidDraft)
	}
	token, err := s.token(ctx, q, false)
	if err != nil {
		return nil, err
	}
	m, err := s.content.Wx.TryMatch(ctx, token, strings.TrimSpace(userID))
	return m.Button, err
}

func (s *Service) Live(ctx context.Context, q Scope) (Live, error) {
	token, err := s.token(ctx, q, false)
	if err != nil {
		return Live{}, err
	}
	return s.live(ctx, token)
}
func (s *Service) live(ctx context.Context, token string) (Live, error) {
	menus, err := s.content.Wx.GetMenus(ctx, token)
	if err != nil {
		return Live{}, err
	}
	l := Live{MenuList: menus}
	if l.Menu == nil {
		current, err := s.content.Wx.CurrentMenu(ctx, token)
		if err != nil {
			return Live{}, err
		}
		if current.IsMenuOpen {
			l.Manual = current.SelfMenuInfo
		}
	} else {
		markUnsupported(l.Menu, KindDefault)
		for i := range l.ConditionalMenu {
			markUnsupported(&l.ConditionalMenu[i], KindConditional)
		}
	}
	raw, err := json.Marshal(l)
	if err != nil {
		return Live{}, err
	}
	l.Revision = fmt.Sprintf("%x", sha256.Sum256(raw))
	return l, nil
}
func markUnsupported(m *wxopen.Menu, kind string) {
	m.Unsupported = m.HasUnknownFields() || validate(Draft{Kind: kind, Button: m.Button, MatchRule: m.MatchRule}, true) != nil
}
func (l Live) conditional(id wxopen.OfficialID) *wxopen.Menu {
	for i := range l.ConditionalMenu {
		if l.ConditionalMenu[i].MenuID == id {
			return &l.ConditionalMenu[i]
		}
	}
	return nil
}

func (s *Service) locked(ctx context.Context, q Scope, work func(context.Context) (State, error)) (State, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	key := "wxcp:menu:lock:" + q.AppID
	token := rand.Text()
	ok, err := s.content.Cache.SetNX(ctx, key, token, time.Minute)
	if err != nil {
		return State{}, err
	}
	if !ok {
		return State{}, ErrConflict
	}
	defer func() {
		release, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		// 释放失败时依赖短期租约过期，操作结果以数据库为准。
		_ = s.content.Cache.ReleaseLock(release, key, token)
	}()
	if q.Recheck != nil {
		if err = q.Recheck(ctx); err != nil {
			return State{}, err
		}
	}
	return work(ctx)
}

func (st State) index(id int64) int {
	return slices.IndexFunc(st.Drafts, func(d Draft) bool { return d.ID == id })
}
func (st State) frozen(id int64) bool {
	p := st.Pending
	if p == nil || p.Transferred {
		return false
	}
	if p.Action == "clear" {
		return true
	}
	if p.Draft != nil && p.Draft.ID == id {
		return true
	}
	i := st.index(id)
	return i >= 0 && p.Action == "delete" && p.OldID == st.Drafts[i].MenuID
}

func (s *Service) Save(ctx context.Context, q Scope, d Draft) (State, error) {
	return s.locked(ctx, q, func(ctx context.Context) (State, error) {
		d.MenuID = ""
		d.PublishedVersion = 0
		return s.save(ctx, q, d, false)
	})
}

func (s *Service) Import(ctx context.Context, q Scope, op Operation) (State, error) {
	return s.locked(ctx, q, func(ctx context.Context) (State, error) {
		l, err := s.Live(ctx, q)
		if err != nil {
			return State{}, err
		}
		if op.Revision != l.Revision {
			return State{}, ErrConflict
		}
		m := l.Menu
		if op.Kind == KindConditional {
			m = l.conditional(op.MenuID)
		}
		if m == nil || m.Unsupported || op.MenuID != "" && m.MenuID != op.MenuID {
			return State{}, ErrInvalidDraft
		}
		name := op.Name
		if name == "" && op.Kind == KindDefault {
			name = "默认菜单"
		}
		return s.save(ctx, q, Draft{ID: op.ID, Version: op.Version, Kind: op.Kind, Name: name, MenuID: m.MenuID, Button: m.Button, MatchRule: m.MatchRule}, true)
	})
}
func (s *Service) save(ctx context.Context, q Scope, d Draft, importing bool) (State, error) {
	d.Name = strings.TrimSpace(d.Name)
	if d.Name == "" {
		return State{}, fmt.Errorf("%w：请填写菜单名称", ErrInvalidDraft)
	}
	if err := validate(d, importing); err != nil {
		return State{}, err
	}
	if d.Button == nil {
		d.Button = []wxopen.MenuButton{}
	}
	return s.store.update(ctx, q, func(st *State) error {
		if st.frozen(d.ID) {
			return ErrPending
		}
		i := st.index(d.ID)
		if d.ID == 0 {
			if d.Version != 0 {
				return ErrConflict
			}
			id, err := s.ids.Next(ctx, "official_menu_workspace")
			if err != nil {
				return err
			}
			d.ID = id
			i = len(st.Drafts)
			st.Drafts = append(st.Drafts, Draft{})
		} else {
			if i < 0 || st.Drafts[i].Version != d.Version || st.Drafts[i].Kind != d.Kind {
				return ErrConflict
			}
			if !importing {
				d.MenuID = st.Drafts[i].MenuID
				d.PublishedVersion = st.Drafts[i].PublishedVersion
			}
		}
		if importing && st.Pending != nil && !st.Pending.Transferred && d.MenuID != "" && (d.MenuID == st.Pending.NewID || d.MenuID == st.Pending.OldID || st.Pending.Action == "publish" && !slices.Contains(st.Pending.Before, d.MenuID)) {
			return ErrPending
		}
		for j, other := range st.Drafts {
			if i != j && (d.Kind == KindDefault && other.Kind == KindDefault || d.MenuID != "" && d.MenuID == other.MenuID) {
				return ErrConflict
			}
		}
		d.Version++
		if importing {
			d.PublishedVersion = d.Version
		}
		d.UpdatedAt = time.Now().UTC()
		d.UpdatedBy = q.Actor
		st.Drafts[i] = d
		return nil
	})
}
func (s *Service) Discard(ctx context.Context, q Scope, op Operation) (State, error) {
	return s.locked(ctx, q, func(ctx context.Context) (State, error) {
		return s.store.update(ctx, q, func(st *State) error {
			i := st.index(op.ID)
			if i < 0 || st.Drafts[i].Version != op.Version {
				return ErrConflict
			}
			if st.frozen(op.ID) {
				return ErrPending
			}
			st.Drafts = slices.Delete(st.Drafts, i, i+1)
			return nil
		})
	})
}
