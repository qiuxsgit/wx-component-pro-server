// Package openaccount 核实授权方与开放平台账号的当前关系。
package openaccount

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

var (
	ErrInUse      = errors.New("该开放平台账号仍有绑定或待核实的微信账号，请先核实或解绑")
	ErrChanged    = errors.New("账号归属或绑定关系已变化，请刷新")
	ErrPermission = errors.New("缺少开放平台账号管理权限，请重新授权")
	ErrBusy       = errors.New("该账号正在核实")
	ErrInvalid    = errors.New("开放平台操作参数有误")
	ErrUpstream   = errors.New("微信暂时无法核实操作结果")
)

type Scope struct {
	TenantID         int64
	AppID, Ownership string
}
type Snapshot struct {
	State     string `json:"state"`
	BindingID string `json:"binding_id"`
	OpenAppID string `json:"open_appid"`
}
type Change struct {
	Action, Name, OpenAppID, ConfirmAppID string
	// AuditBefore 可选输出。刷新记录锁内原值，写操作记录微信实时确认的前值。
	AuditBefore *Snapshot
}

type binding struct {
	Snapshot
	action, previous, name string
	failed                 bool
}
type groupInfo struct{ name, source string }
type store interface {
	identityStore
	load(context.Context, string) (Scope, binding, bool, error)
	save(context.Context, Scope, binding, binding, groupInfo) (binding, error)
}
type TokenProvider interface {
	Token(context.Context, string) (string, error)
}
type Client interface {
	GetOpenAccount(context.Context, string, string) (string, error)
	CreateOpenAccount(context.Context, string, string) (string, error)
	BindOpenAccount(context.Context, string, string, string) error
	UnbindOpenAccount(context.Context, string, string, string) error
}
type Service struct {
	repo   store
	locks  cache.Cache
	tokens TokenProvider
	wx     Client
}

func NewService(repo store, locks cache.Cache, tokens TokenProvider, wx Client) *Service {
	return &Service{repo, locks, tokens, wx}
}

func (s *Service) Resolve(ctx context.Context, appID string) (Scope, error) {
	sc, _, _, err := s.repo.load(ctx, appID)
	return sc, err
}
func (s *Service) Current(ctx context.Context, scope Scope) (Snapshot, error) {
	sc, b, _, err := s.repo.load(ctx, scope.AppID)
	if err != nil {
		return Snapshot{}, err
	}
	if sc != scope {
		return Snapshot{}, ErrChanged
	}
	return b.Snapshot, nil
}

func (s *Service) Apply(ctx context.Context, scope Scope, in Change) (Snapshot, error) {
	switch in.Action {
	case "refresh", "create":
	case "bind", "unbind":
		if in.OpenAppID == "" || in.Action == "unbind" && in.ConfirmAppID != scope.AppID {
			return Snapshot{}, ErrInvalid
		}
	default:
		return Snapshot{}, ErrInvalid
	}
	key, owner := "wxcp:open-account:"+scope.AppID, rand.Text()
	ok, err := s.locks.SetNX(ctx, key, owner, time.Minute)
	if err != nil {
		return Snapshot{}, err
	}
	if !ok {
		return Snapshot{}, ErrBusy
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := s.locks.ReleaseLock(cleanup, key, owner); err != nil {
			slog.Warn("开放平台账号锁释放失败")
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	sc, old, allowed, err := s.repo.load(ctx, scope.AppID)
	if err != nil {
		return Snapshot{}, err
	}
	if sc != scope {
		return Snapshot{}, ErrChanged
	}
	if in.Action == "refresh" && in.AuditBefore != nil {
		*in.AuditBefore = old.Snapshot
	}
	if !allowed {
		return s.failed(ctx, sc, old, old, ErrPermission)
	}
	token, err := s.tokens.Token(ctx, sc.AppID)
	if err != nil {
		return s.failed(ctx, sc, old, old, ErrUpstream)
	}
	actual, err := s.wx.GetOpenAccount(ctx, token, sc.AppID)
	if err != nil {
		return s.failed(ctx, sc, old, old, upstream(err))
	}
	current, err := s.confirm(ctx, sc, old, old, actual, false)
	if err != nil {
		return Snapshot{}, err
	}
	if in.Action == "refresh" {
		return current.Snapshot, nil
	}
	if in.AuditBefore != nil {
		*in.AuditBefore = current.Snapshot
	}
	// 上一笔未决时，本次只能核实，不能重新提交。
	if old.State == "pending" {
		return current.Snapshot, ErrChanged
	}
	if in.Action == "bind" && actual == in.OpenAppID || in.Action == "unbind" && actual == "" {
		return current.Snapshot, nil
	}
	if in.Action == "unbind" && actual != in.OpenAppID || in.Action != "unbind" && actual != "" {
		return current.Snapshot, ErrChanged
	}

	pending := current
	pending.State = "pending"
	pending.previous = actual
	pending.action = in.Action
	switch in.Action {
	case "create":
		pending.name = in.Name
	case "bind":
		pending.OpenAppID = in.OpenAppID
	}
	pending, err = s.repo.save(ctx, sc, current, pending, groupInfo{})
	if err != nil {
		return Snapshot{}, err
	}
	var writeErr error
	result := pending
	switch in.Action {
	case "create":
		result.OpenAppID, writeErr = s.wx.CreateOpenAccount(ctx, token, sc.AppID)
	case "bind":
		writeErr = s.wx.BindOpenAccount(ctx, token, sc.AppID, in.OpenAppID)
	case "unbind":
		writeErr = s.wx.UnbindOpenAccount(ctx, token, sc.AppID, in.OpenAppID)
	}
	var rejected *wxopen.APIError
	// 解绑仅凭 89003（不可解绑）能确认拒绝，系统或未知错误无法排除解绑已生效。
	refused := errors.As(writeErr, &rejected) && (in.Action != "unbind" || rejected.ErrCode == 89003)
	actual, err = s.wx.GetOpenAccount(ctx, token, sc.AppID)
	if err != nil {
		if refused {
			return s.failed(ctx, sc, pending, result, rejected)
		}
		return s.failed(ctx, sc, pending, result, nil)
	}
	// 手填目标只随本次请求使用，回查成功后再按实际关系入库。
	if in.Action == "bind" {
		result.OpenAppID = in.OpenAppID
	}
	final, err := s.confirm(ctx, sc, pending, result, actual, refused)
	if err != nil {
		return Snapshot{}, err
	}
	if refused {
		return final.Snapshot, rejected
	}
	if writeErr != nil {
		return final.Snapshot, ErrUpstream
	}
	if in.Action == "unbind" && actual != "" || in.Action != "unbind" && actual != result.OpenAppID {
		return final.Snapshot, ErrChanged
	}
	return final.Snapshot, nil
}

func upstream(err error) error {
	var api *wxopen.APIError
	if errors.As(err, &api) {
		return api
	}
	return ErrUpstream
}

func (s *Service) failed(ctx context.Context, sc Scope, old, next binding, cause error) (Snapshot, error) {
	next.failed = true
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	b, err := s.repo.save(save, sc, old, next, groupInfo{})
	if err != nil {
		return Snapshot{}, err
	}
	return b.Snapshot, cause
}

func (s *Service) confirm(ctx context.Context, sc Scope, old, attempt binding, actual string, refused bool) (binding, error) {
	next := binding{Snapshot: Snapshot{State: "unbound", OpenAppID: actual}}
	group := groupInfo{source: "discovered"}
	if actual != "" {
		next.State = "bound"
		if !refused && actual == attempt.OpenAppID {
			switch attempt.action {
			case "create":
				group = groupInfo{attempt.name, "created"}
			case "bind":
				group.source = "manual"
			}
		}
	}
	previous := old.OpenAppID
	if old.State == "pending" {
		previous = old.previous
	}
	// 丢失解绑响应时即使又查到原目标，也不能复活旧身份。
	if previous == actual && old.State != "unmanaged" && (old.action != "unbind" || refused) {
		next.BindingID = old.BindingID
	}
	return s.repo.save(ctx, sc, old, next, group)
}
