package officialmenu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type Pending struct {
	ID          int64               `json:"id,string"`
	Transferred bool                `json:"transferred,omitempty"`
	Action      string              `json:"action,omitempty"`
	Stage       string              `json:"stage,omitempty"`
	Draft       *Draft              `json:"draft,omitempty"`
	OldID       wxopen.OfficialID   `json:"old_id,omitempty"`
	NewID       wxopen.OfficialID   `json:"new_id,omitempty"`
	Before      []wxopen.OfficialID `json:"before,omitempty"`
}

func (s *Service) Publish(ctx context.Context, q Scope, op Operation) (State, error) {
	return s.execute(ctx, q, op, "publish")
}
func (s *Service) Remove(ctx context.Context, q Scope, op Operation) (State, error) {
	if op.Action != "delete" && op.Action != "clear" {
		return State{}, ErrInvalidDraft
	}
	return s.execute(ctx, q, op, op.Action)
}

func (s *Service) confirmed(ctx context.Context, q Scope, op Operation) (Live, string, error) {
	token, err := s.token(ctx, q, false)
	if err != nil {
		return Live{}, "", err
	}
	l, err := s.live(ctx, token)
	if err != nil {
		return Live{}, "", err
	}
	if l.Revision != op.Revision {
		return Live{}, "", ErrConflict
	}
	return l, token, nil
}

func (p *Pending) prepare(st *State, l Live, op Operation) error {
	if st.Pending != nil {
		return ErrPending
	}
	for _, m := range l.ConditionalMenu {
		p.Before = append(p.Before, m.MenuID)
	}
	switch p.Action {
	case "clear":
		if l.Menu == nil || op.MenuID != "" {
			return ErrConflict
		}
	case "delete":
		if l.conditional(op.MenuID) == nil {
			return ErrConflict
		}
		p.OldID = op.MenuID
	case "publish":
		i := st.index(op.ID)
		if i < 0 || st.Drafts[i].Version != op.Version {
			return ErrConflict
		}
		d := st.Drafts[i]
		if err := validate(d, true); err != nil {
			return err
		}
		target := l.Menu
		if d.Kind == KindConditional {
			target = l.conditional(d.MenuID)
		}
		if d.PublishedVersion == d.Version && matches(&d, target) {
			return fmt.Errorf("%w：此版本已发布", ErrConflict)
		}
		p.Draft = &d
		if d.Kind == KindConditional {
			if l.Menu == nil {
				return fmt.Errorf("%w：请先发布默认菜单", ErrInvalidDraft)
			}
			if d.MenuID != "" {
				if l.conditional(d.MenuID) != nil {
					p.OldID = d.MenuID
				} else if op.Action != "create" {
					return fmt.Errorf("%w：旧菜单已不存在，请确认按新菜单发布", ErrConflict)
				}
			}
		}
	}
	st.Pending = p
	return nil
}

func (s *Service) execute(ctx context.Context, q Scope, op Operation, action string) (State, error) {
	return s.locked(ctx, q, func(ctx context.Context) (State, error) {
		l, token, err := s.confirmed(ctx, q, op)
		if err != nil {
			return State{}, err
		}
		id, err := s.ids.Next(ctx, "official_menu_pending")
		if err != nil {
			return State{}, err
		}
		p := Pending{ID: id, Stage: "sending", Action: action}
		_, err = s.store.update(ctx, q, func(st *State) error { return p.prepare(st, l, op) })
		if err != nil {
			return State{}, err
		}
		wx := s.content.Wx
		switch action {
		case "clear":
			err = wx.DeleteMenu(ctx, token)
		case "delete":
			err = wx.DeleteConditional(ctx, token, p.OldID)
		case "publish":
			if p.Draft.Kind == KindDefault {
				err = wx.CreateMenu(ctx, token, p.Draft.Button)
			} else {
				p.NewID, err = wx.AddConditional(ctx, token, p.Draft.Button, *p.Draft.MatchRule)
			}
		}
		if err != nil {
			var api *wxopen.APIError
			if !errors.As(err, &api) {
				return State{}, ErrPending
			}
			if _, clearErr := s.finish(ctx, q, p, nil); clearErr != nil {
				return State{}, ErrPending
			}
			return State{}, err
		}
		if p.NewID != "" {
			if slices.Contains(p.Before, p.NewID) {
				return State{}, ErrPending
			}
			if err = s.recordCreated(ctx, q, &p); err != nil {
				return State{}, ErrPending
			}
			if p.OldID != "" {
				if err = wx.DeleteConditional(ctx, token, p.OldID); err != nil {
					return State{}, ErrPending
				}
			}
		}
		after, err := s.live(ctx, token)
		if err != nil || !p.verified(after, false) {
			return State{}, ErrPending
		}
		return s.finish(ctx, q, p, &after)
	})
}

func (s *Service) recordCreated(ctx context.Context, q Scope, p *Pending) error {
	p.Stage = "created"
	_, err := s.store.update(ctx, q, func(st *State) error {
		if st.Pending == nil || st.Pending.ID != p.ID || st.Pending.Transferred {
			return ErrConflict
		}
		st.Pending = p
		return nil
	})
	return err
}

func matches(d *Draft, m *wxopen.Menu) bool {
	if m == nil || m.Unsupported {
		return false
	}
	a, _ := json.Marshal(wxopen.Menu{Button: d.Button, MatchRule: d.MatchRule})
	b, _ := json.Marshal(wxopen.Menu{Button: m.Button, MatchRule: m.MatchRule})
	return string(a) == string(b)
}

// When the create response was lost, only a unique new matching menu
// identifies the result. An old menu with identical content never qualifies.
func (p *Pending) findNew(l Live, manual bool) wxopen.OfficialID {
	if p.NewID != "" {
		if m := l.conditional(p.NewID); m != nil && (manual || matches(p.Draft, m)) {
			return p.NewID
		}
		return ""
	}
	var candidate wxopen.OfficialID
	for i, m := range l.ConditionalMenu {
		if !slices.Contains(p.Before, m.MenuID) && matches(p.Draft, &l.ConditionalMenu[i]) {
			if candidate != "" {
				return ""
			}
			candidate = m.MenuID
		}
	}
	return candidate
}

func (p *Pending) verified(l Live, manual bool) bool {
	switch p.Action {
	case "clear":
		return l.Menu == nil && l.Manual == nil
	case "delete":
		return l.conditional(p.OldID) == nil
	}
	if p.Draft.Kind == KindDefault {
		if !matches(p.Draft, l.Menu) {
			return false
		}
		for _, id := range p.Before {
			if !manual && l.conditional(id) == nil {
				return false
			}
		}
		p.NewID = l.Menu.MenuID
		return true
	}
	next := p.findNew(l, manual)
	if next == "" {
		return false
	}
	p.NewID = next
	return l.conditional(p.OldID) == nil
}

func (s *Service) Resolve(ctx context.Context, q Scope, op Operation) (State, error) {
	return s.locked(ctx, q, func(ctx context.Context) (State, error) {
		st, err := s.Drafts(ctx, q)
		if err != nil {
			return State{}, err
		}
		if st.Pending == nil || op.PendingID != st.Pending.ID {
			return State{}, ErrConflict
		}
		p := *st.Pending
		l, token, err := s.confirmed(ctx, q, op)
		if err != nil {
			return State{}, err
		}
		if p.Transferred {
			if op.Action != "release" {
				return State{}, ErrConflict
			}
			return s.finish(ctx, q, p, nil)
		}
		// 人工核对允许确认默认菜单已生效，即使微信同时移除了个性化菜单。
		verified := p.verified(l, true)
		both := p.Action == "publish" && p.OldID != "" && l.conditional(p.OldID) != nil && p.NewID != "" && l.conditional(p.NewID) != nil
		switch op.Action {
		case "verify":
			if !verified {
				return State{}, ErrPending
			}
		case "release":
			if both || verified {
				return State{}, ErrPending
			}
			return s.finish(ctx, q, p, nil)
		case "keep", "cleanup":
			if !both {
				return State{}, ErrConflict
			}
			if op.Action == "cleanup" {
				if err = s.recordCreated(ctx, q, &p); err != nil {
					return State{}, err
				}
				if err = s.content.Wx.DeleteConditional(ctx, token, p.OldID); err != nil {
					return State{}, ErrPending
				}
				l, err = s.live(ctx, token)
				if err != nil || !p.verified(l, true) {
					return State{}, ErrPending
				}
			}
		default:
			return State{}, ErrInvalidDraft
		}
		return s.finish(ctx, q, p, &l)
	})
}

func (s *Service) finish(ctx context.Context, q Scope, p Pending, confirmed *Live) (State, error) {
	return s.store.update(ctx, q, func(st *State) error {
		if st.Pending == nil || st.Pending.ID != p.ID || st.Pending.Transferred != p.Transferred {
			return ErrConflict
		}
		if confirmed != nil {
			for i := range st.Drafts {
				d := &st.Drafts[i]
				switch {
				case p.Action == "clear" || p.Action == "delete" && d.MenuID == p.OldID,
					p.Action == "publish" && p.Draft.Kind == KindDefault && d.Kind == KindConditional && slices.Contains(p.Before, d.MenuID) && confirmed.conditional(d.MenuID) == nil:
					d.MenuID = ""
				case p.Action == "publish" && d.ID == p.Draft.ID:
					d.MenuID = p.NewID
					d.PublishedVersion = p.Draft.Version
				case p.Action == "publish" && p.NewID != "" && d.MenuID == p.NewID:
					return ErrConflict
				}
			}
		}
		st.Pending = nil
		return nil
	})
}
