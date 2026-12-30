package mpregistration

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type WeChat interface {
	FastRegisterMiniProgram(context.Context, string, string) (wxopen.FastRegistration, error)
}

type SourceTokens interface {
	Token(context.Context, string) (string, error)
}

type Authorization interface {
	ComponentAppID() string
	ExchangeExpected(context.Context, string, string) (string, error)
}

type Claims interface {
	ClaimRegisteredMiniProgram(context.Context, string, authorizer.RegistrationScope) (authorizer.OwnershipChange, error)
}

type Deps struct {
	Direct         DirectWeChat
	Box            *secretbox.Box
	ComponentToken func(context.Context) (string, error)
	Phone          func(context.Context) (string, error)
	Store          *Repository
	WeChat         WeChat
	Tokens         SourceTokens
	Flow           Authorization
	Claims         Claims
	Hosts          func(context.Context) ([]string, error)
	Logger         *slog.Logger
}

type Service struct{ deps Deps }

func New(deps Deps) *Service {
	if deps.Logger == nil {
		deps.Logger = slog.Default()
	}
	return &Service{deps: deps}
}

func (s *Service) ListSources(ctx context.Context, tenantID int64) ([]Source, error) {
	return s.deps.Store.listSources(ctx, tenantID)
}

func (s *Service) Start(ctx context.Context, actor Actor, appid, returnOrigin string, ack int64) (StartResult, error) {
	hosts, err := s.deps.Hosts(ctx)
	if err != nil {
		return StartResult{}, err
	}
	redirect, err := url.Parse(returnOrigin)
	if err != nil || redirect.Scheme != "https" || redirect.User != nil || redirect.Hostname() == "" ||
		redirect.Path != "" || redirect.RawQuery != "" || redirect.ForceQuery || redirect.Fragment != "" ||
		!slices.ContainsFunc(hosts, func(host string) bool { return strings.EqualFold(host, redirect.Hostname()) }) {
		return StartResult{}, ErrOrigin
	}
	componentID := s.deps.Flow.ComponentAppID()
	if componentID == "" {
		return StartResult{}, ErrPlatform
	}
	if !appIDPattern.MatchString(appid) {
		return StartResult{}, ErrSource
	}
	var random [32]byte
	rand.Read(random[:])
	state := base64.RawURLEncoding.EncodeToString(random[:])
	hash := sha256.Sum256([]byte(state))
	result, err := s.deps.Store.start(ctx, actor, appid, ack, hash[:])
	if err != nil || result.Conflict != nil {
		return result, err
	}
	redirect.Path = fmt.Sprintf("/tenants/%d/mini-program-registration/%d", actor.TenantID, result.Attempt.ID)
	redirect.RawQuery = url.Values{"state": {state}}.Encode()
	target := url.URL{Scheme: "https", Host: "mp.weixin.qq.com", Path: "/cgi-bin/fastregisterauth"}
	target.RawQuery = url.Values{
		"appid": {appid}, "component_appid": {componentID}, "copy_wx_verify": {"0"}, "redirect_uri": {redirect.String()},
	}.Encode()
	result.URL = target.String()
	return result, nil
}

func (s *Service) Latest(ctx context.Context, actor Actor) (*Attempt, error) {
	row, err := s.deps.Store.latest(ctx, actor)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out, err := s.result(ctx, row)
	return &out, err
}

func (s *Service) Get(ctx context.Context, actor Actor, id int64) (Attempt, error) {
	row, err := s.deps.Store.get(ctx, actor, id)
	if err != nil {
		return Attempt{}, err
	}
	out, err := s.result(ctx, row)
	if err != nil {
		return Attempt{}, err
	}
	if err = s.details(ctx, row, &out); err != nil {
		return Attempt{}, err
	}
	return out, nil
}

func (s *Service) List(ctx context.Context, actor Actor, limit, offset int) ([]Attempt, int64, error) {
	return s.Search(ctx, actor, Filter{Limit: limit, Offset: offset})
}

func (s *Service) Search(ctx context.Context, actor Actor, filter Filter) ([]Attempt, int64, error) {
	rows, total, err := s.deps.Store.list(ctx, actor, filter)
	if err != nil {
		return nil, 0, err
	}
	items := make([]Attempt, 0, len(rows))
	for _, row := range rows {
		attempt, err := s.result(ctx, row)
		if err != nil {
			return nil, 0, err
		}
		items = append(items, attempt)
	}
	return items, total, nil
}

func (s *Service) result(ctx context.Context, row storedAttempt) (Attempt, error) {
	result := row.Attempt
	result.Status = row.status()
	if result.Status == Partial {
		ok, err := attached(ctx, s.deps.Store.db, row.tenantID, result.AppID)
		if err != nil {
			return Attempt{}, err
		}
		if ok {
			result.Status, result.Recovery, result.Message = Succeeded, "", ""
		}
	}
	return result, nil
}

func (s *Service) Cancel(ctx context.Context, actor Actor, id int64) (Attempt, error) {
	row, err := s.deps.Store.get(ctx, actor, id)
	if err != nil {
		return Attempt{}, err
	}
	if row.Kind != Official {
		return Attempt{}, ErrInvalid
	}
	if row.status() != Awaiting {
		return s.result(ctx, row)
	}
	if err = s.deps.Store.cancel(ctx, actor, id); err != nil {
		return Attempt{}, err
	}
	return s.Get(ctx, actor, id)
}

var appIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

func (s *Service) Confirm(ctx context.Context, actor Actor, id int64, state, ticket, requestID string, recheck func(context.Context) error) (Attempt, error) {
	row, err := s.deps.Store.get(ctx, actor, id)
	if err != nil {
		return Attempt{}, err
	}
	if row.Kind != Official || row.accountID != actor.AccountID || row.platform != actor.Platform || row.actorVersion != nil && *row.actorVersion != actor.SessionVersion {
		return Attempt{}, ErrNotFound
	}
	hash := sha256.Sum256([]byte(state))
	if len(state) != 43 || subtle.ConstantTimeCompare(hash[:], row.stateHash) != 1 || ticket == "" || len(ticket) > 2048 {
		return Attempt{}, ErrState
	}
	if row.status() != Awaiting {
		return s.result(ctx, row)
	}

	if _, err = lookupSource(ctx, s.deps.Store.db, actor.TenantID, row.SourceAppID); err != nil {
		if !errors.Is(err, ErrSource) {
			return Attempt{}, err
		}
		return s.failBeforeSubmission(ctx, actor, id, ErrSource.Error())
	}
	token, err := s.deps.Tokens.Token(ctx, row.SourceAppID)
	if err != nil {
		return s.failBeforeSubmission(ctx, actor, id, "暂时无法获取公众号授权，请检查授权后重新发起")
	}
	if err = recheck(ctx); err != nil {
		return Attempt{}, err
	}
	ticketHash := sha256.Sum256([]byte(ticket))
	// A disconnected browser must not leave an acquired attempt without a result.
	work, done := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
	defer done()
	scope := authorizer.RegistrationScope{
		Platform: actor.Platform,
		TenantID: actor.TenantID, AccountID: actor.AccountID, SessionVersion: actor.SessionVersion, SourceAppID: row.SourceAppID,
	}
	won, err := s.deps.Store.acquire(work, id, requestID, ticketHash[:], scope)
	if errors.Is(err, authorizer.ErrRegistrationScope) {
		return s.failBeforeSubmission(work, actor, id, authorizer.ErrRegistrationScope.Error())
	}
	if err != nil {
		return Attempt{}, err
	}
	if !won {
		// Either a concurrent confirmation won, the attempt expired, or the source lost eligibility.
		return s.failBeforeSubmission(work, actor, id, ErrSource.Error())
	}

	result := row.Attempt
	result.RequestID = requestID
	result.ExpiresAt = time.Now().Add(time.Minute)
	request, cancelRequest := context.WithTimeout(work, 10*time.Second)
	created, err := s.deps.WeChat.FastRegisterMiniProgram(request, token, ticket)
	cancelRequest()
	switch {
	case err != nil:
		message := rejectionMessage(err)
		result.Status, result.Message = Failed, message
		if message == "" {
			result.Status = Unknown
		}
	case !appIDPattern.MatchString(created.AppID) || created.AppID == row.SourceAppID:
		result.Status = Unknown
	default:
		result = s.complete(work, scope, result, created, recheck)
	}
	if err = s.deps.Store.save(work, result); err != nil {
		s.logPersistence(result)
		return Attempt{}, errors.New("暂时无法读取注册结果，请稍后查看进度")
	}
	return result, nil
}

func (s *Service) failBeforeSubmission(ctx context.Context, actor Actor, id int64, message string) (Attempt, error) {
	if err := s.deps.Store.finishAwaiting(ctx, id, Failed, message); err != nil {
		return Attempt{}, err
	}
	return s.Get(ctx, actor, id)
}

func (s *Service) complete(ctx context.Context, scope authorizer.RegistrationScope, result Attempt, created wxopen.FastRegistration, recheck func(context.Context) error) Attempt {
	result.Status, result.AppID, result.Recovery = Partial, created.AppID, authorizeExisting
	if created.Verified != nil {
		result.Verification = "unverified"
		if *created.Verified {
			result.Verification = "verified"
		}
	}
	progress := result
	progress.Status = Processing
	if err := s.deps.Store.save(ctx, progress); err != nil {
		s.logPersistence(progress)
	}
	if created.AuthorizationCode == "" {
		return result
	}
	if _, err := s.deps.Flow.ExchangeExpected(ctx, created.AuthorizationCode, result.AppID); err != nil {
		return result
	}

	result.Recovery = contactPlatform
	progress.Recovery = contactPlatform
	if err := s.deps.Store.save(ctx, progress); err != nil {
		s.logPersistence(progress)
	}
	bind, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := recheck(bind); err != nil {
		return result
	}
	if _, err := lookupSource(bind, s.deps.Store.db, scope.TenantID, result.SourceAppID); err != nil {
		return result
	}
	if _, err := s.deps.Claims.ClaimRegisteredMiniProgram(bind, result.AppID, scope); err == nil {
		result.Status, result.Recovery = Succeeded, ""
	}
	return result
}

func (s *Service) logPersistence(result Attempt) {
	s.deps.Logger.Warn("注册结果暂未保存", "attempt_id", result.ID, "request_id", result.RequestID, "appid", result.AppID, "status", result.Status)
}

func rejectionMessage(err error) string {
	var upstream *wxopen.APIError
	if !errors.As(err, &upstream) {
		return ""
	}
	switch upstream.ErrCode {
	case 40001:
		return "公众号授权暂不可用，请检查授权后重新发起"
	case 61028, 61029, 61060:
		return "平台暂未开通快速注册，请联系平台"
	case 61051, 61054, 61061:
		return "微信不支持使用这个公众号主体注册，请选择其他账号"
	case 61052:
		return "该公众号尚未完成微信认证，请完成认证或选择其他账号"
	case 61053, 61055:
		return "该公众号主体的注册额度已用完，请选择其他账号"
	case 61056:
		return "微信要求这个主体复用认证资质，请更换账号或联系平台"
	case 61057:
		return "微信还有一笔注册正在处理，请稍后再试"
	case 61058:
		return "微信确认凭证已失效，请重新发起"
	default:
		return ""
	}
}
