package authflow

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/token"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

// ComponentTokenProvider 提供服务商令牌，并能在微信判定令牌失效时作废缓存。
//
// Invalidate 是必需能力而非可选项：任何持有同一 appsecret 的系统都可能调 api_component_token，
// 微信一换发新 component_access_token，本服务缓存里那个立刻作废，而 TTL 未到、
// 本服务感知不到，最长可持续约 2 小时（多实例误配 MC_TYPE=local 同理）。
// 这段窗口里到达的 authorized 事件换不到 refresh_token 就是永久丢失。
type ComponentTokenProvider interface {
	Token(ctx context.Context) (string, error)
	Invalidate(ctx context.Context) error
}

// WxClient 是本域需要的最小微信能力，窄接口便于测试替换。
type WxClient interface {
	SendCustomText(ctx context.Context, token, openID, content string) error
	CreatePreAuthCode(ctx context.Context, componentToken, componentAppID string) (string, int, error)
	QueryAuth(ctx context.Context, componentToken, componentAppID, authCode string) (*wxopen.AuthResult, error)
	GetAuthorizerInfo(ctx context.Context, componentToken, componentAppID, authorizerAppID string) (*wxopen.AuthorizerInfo, error)
}

// AuthorizerStore 是本域需要的最小仓储能力。
// 全部是窄方法——本项目禁止全覆盖写入，理由见 internal/authorizer/repository.go 的说明。
type AuthorizerStore interface {
	GetProfile(ctx context.Context, appID string) (*authorizer.Profile, error)
	SaveProfile(ctx context.Context, p *authorizer.Profile) error
	SaveRefreshToken(ctx context.Context, appID, refreshToken string) error
	SaveAccessToken(ctx context.Context, appID, accessToken string, expiresAt time.Time) error
	SetAuthStatus(ctx context.Context, appID string, status int8, at time.Time) error
}

// Service 承载授权链路。
type Service struct {
	// RecoverRegistration reconciles a signed registration event that arrived before authorization.
	RecoverRegistration func(context.Context, string) error
	mc                  cache.Cache
	wx                  WxClient
	comp                ComponentTokenProvider
	store               AuthorizerStore
	componentAppID      string
	logger              *slog.Logger
}

// NewService 构造授权链路服务。
func NewService(wx WxClient, comp ComponentTokenProvider, store AuthorizerStore, componentAppID string, logger *slog.Logger, mc cache.Cache) *Service {
	return &Service{mc: mc, wx: wx, comp: comp, store: store, componentAppID: componentAppID, logger: logger}
}

// callWithComponentToken 取服务商令牌执行一次微信调用；微信判定令牌失效
// （40001/42001/40014）时作废缓存、重取令牌、**只重试一次**。
//
// 为什么必须有：本服务未必是 component_access_token 的唯一持有者——其它持有同一 appsecret 的系统
// 也可能调 api_component_token，微信换发后本地缓存里的那个立刻作废，而 TTL 未到、
// 提前刷新窗口未进，本服务会拿着死 token 打微信最长约 2 小时。这段窗口里到达的
// authorized 事件一旦 QueryAuth 返 40001，该次授权的 refresh_token 就永久拿不到：
// 微信不重推、幂等键也会拦掉重推，凭据不可再生。
//
// 只重试一次而不是循环：令牌类错误若持续出现，无限重试只会把微信接口打爆、放大故障。
//
// 不复用 pkg/wxopen 的 ComponentAPI facade：它把 token 放在 access_token 查询键上，
// 而服务商接口要的是 component_access_token，直接用会全部 40001。
func callWithComponentToken[T any](ctx context.Context, comp ComponentTokenProvider, op string,
	call func(ctx context.Context, compToken string) (T, error)) (T, error) {
	var zero T

	compToken, err := comp.Token(ctx)
	if err != nil {
		return zero, fmt.Errorf("%s 取服务商令牌: %w", op, err)
	}
	out, err := call(ctx, compToken)
	if err == nil {
		return out, nil
	}
	if !wxopen.IsTokenInvalid(err) {
		return zero, fmt.Errorf("%s: %w", op, err)
	}

	if invErr := comp.Invalidate(ctx); invErr != nil {
		return zero, fmt.Errorf("%s 作废失效的服务商令牌: %w", op, invErr)
	}
	compToken, err = comp.Token(ctx)
	if err != nil {
		return zero, fmt.Errorf("%s 重取服务商令牌: %w", op, err)
	}
	out, err = call(ctx, compToken)
	if err != nil {
		return zero, fmt.Errorf("%s 令牌自愈后重试仍失败: %w", op, err)
	}
	return out, nil
}

// PreAuthCode 取预授权码。
func (s *Service) PreAuthCode(ctx context.Context) (string, error) {
	code, _, err := s.PreAuthCodeExpiry(ctx)
	return code, err
}

func (s *Service) PreAuthCodeExpiry(ctx context.Context) (string, int, error) {
	type preAuth struct {
		code    string
		seconds int
	}
	result, err := callWithComponentToken(ctx, s.comp, "authflow.PreAuthCode", func(ctx context.Context, token string) (preAuth, error) {
		code, seconds, err := s.wx.CreatePreAuthCode(ctx, token, s.componentAppID)
		return preAuth{code, seconds}, err
	})
	if err == nil && result.code == "" {
		err = fmt.Errorf("authflow.PreAuthCode: 微信返回空预授权码")
	}
	return result.code, result.seconds, err
}

// CompleteAuthorization 用授权码换授权信息并落库，返回授权方 appid。
//
// [重要] 落库顺序：**refresh_token 必须最先落**。它不可再生——微信只在
// api_query_auth 与授权推送事件里下发，不提供查询接口。中途失败时宁可账号信息缺失
// （下次拉取可补），也不能丢它。因此 refresh_token 落库失败即整体失败，
// 不继续写入制造「有账号无凭据」的半残记录。
func (s *Service) CompleteAuthorization(ctx context.Context, authCode string) (string, error) {
	return s.completeAuthorization(ctx, authCode, "")
}

func (s *Service) completeAuthorization(ctx context.Context, authCode, expectedAppID string) (string, error) {
	if authCode == "" {
		return "", fmt.Errorf("authflow.CompleteAuthorization: authCode 为空")
	}

	auth, err := callWithComponentToken(ctx, s.comp, "authflow.CompleteAuthorization 换取授权信息",
		func(ctx context.Context, compToken string) (*wxopen.AuthResult, error) {
			return s.wx.QueryAuth(ctx, compToken, s.componentAppID, authCode)
		})
	if err != nil {
		return "", err
	}
	if auth.AuthorizerAppID == "" {
		return "", fmt.Errorf("authflow.CompleteAuthorization: 微信未返回 authorizer_appid")
	}
	if expectedAppID != "" && auth.AuthorizerAppID != expectedAppID {
		return "", ErrUnexpectedAppID
	}
	if auth.RefreshToken == "" {
		// 没有 refresh_token 这次授权就等于白做——必须报错让调用方看见。
		return "", fmt.Errorf("authflow.CompleteAuthorization(%s): 微信未返回 refresh_token", auth.AuthorizerAppID)
	}

	// 第一优先级：落不可再生的凭据。落库失败即整体失败，不继续写任何东西。
	if err := s.store.SaveRefreshToken(ctx, auth.AuthorizerAppID, auth.RefreshToken); err != nil {
		return "", fmt.Errorf("authflow.CompleteAuthorization 落 refresh_token: %w", err)
	}

	// 之后的失败都只记日志不中断：凭据已经安全落地，账号信息与 access_token 下次都能补。
	if auth.AccessToken != "" && auth.ExpiresIn > 0 {
		expiresAt, err := token.ExpiresAtFrom(auth.ExpiresIn, token.DefaultExpirySafetyPad)
		if err != nil {
			s.logger.Warn("authflow: access_token 过期时间异常，跳过落库", "appid", auth.AuthorizerAppID, "err", err)
		} else if err := s.store.SaveAccessToken(ctx, auth.AuthorizerAppID, auth.AccessToken, expiresAt); err != nil {
			s.logger.Warn("authflow: 落 access_token 失败，下次刷新会补", "appid", auth.AuthorizerAppID, "err", err)
		}
	}

	info, err := callWithComponentToken(ctx, s.comp, "authflow.CompleteAuthorization 拉授权方账号信息",
		func(ctx context.Context, compToken string) (*wxopen.AuthorizerInfo, error) {
			return s.wx.GetAuthorizerInfo(ctx, compToken, s.componentAppID, auth.AuthorizerAppID)
		})
	if err != nil {
		s.logger.Warn("authflow: 拉授权方账号信息失败，凭据已落库，可后续补齐",
			"appid", auth.AuthorizerAppID, "err", err)
		return auth.AuthorizerAppID, nil
	}

	profile := &authorizer.Profile{
		AppID:         auth.AuthorizerAppID,
		AccountType:   info.AccountType,
		NickName:      info.NickName,
		HeadImg:       info.HeadImg,
		UserName:      info.UserName,
		Alias:         info.Alias,
		PrincipalName: info.PrincipalName,
		ServiceType:   info.ServiceType,
		VerifyType:    info.VerifyType,
		FuncIDs:       auth.FuncIDs,
		RawInfo:       info.Raw,
	}
	if err := s.store.SaveProfile(ctx, profile); err != nil {
		s.logger.Warn("authflow: 落授权方账号信息失败，凭据已落库", "appid", auth.AuthorizerAppID, "err", err)
	} else if err := s.store.SetAuthStatus(ctx, auth.AuthorizerAppID, authorizer.AuthStatusAuthorized, time.Now()); err != nil {
		// [重要] 状态必须在这里补：SaveProfile 命中已有行时走 update 分支，刻意不碰
		// auth_status/authorized_at（窄方法原则，避免一次拉账号信息就把状态覆盖掉）。
		// 没有这一步，「授权 → 取消 → 重新授权」之后 auth_status 会永远停在 0，
		// /inner/authorizer 对一个完全正常的授权方返回 auth_status:0。
		// 放在 service 而非 handler：/inner/auth-callback 那条路径才能一并覆盖。
		// 失败按本流程既有降级约定只 Warn 不中断——凭据已落库，状态可后补。
		s.logger.Warn("authflow: 置授权状态失败，凭据与账号信息已落库",
			"appid", auth.AuthorizerAppID, "err", err)
	}

	// 凭据已落库不打值，只记 appid 与权限集数量。
	s.logger.Info("authflow: 授权完成", "appid", auth.AuthorizerAppID, "func_count", len(auth.FuncIDs))
	return auth.AuthorizerAppID, nil
}

// SyncAuthorizedProfile 供工作台同步资料。即使拉取期间收到取消授权事件，也不改写授权状态。
func (s *Service) SyncAuthorizedProfile(ctx context.Context, appID string) error {
	cur, err := s.store.GetProfile(ctx, appID)
	if err != nil {
		return err
	}
	if cur.AuthStatus != authorizer.AuthStatusAuthorized {
		return authorizer.ErrNeedReauth
	}
	return s.fetchAndSaveProfile(ctx, appID)
}

// api_get_authorizer_info 只需服务商令牌与 appid，权限集来自同一响应里的 authorization_info。
func (s *Service) fetchAndSaveProfile(ctx context.Context, appID string) error {
	if appID == "" {
		return fmt.Errorf("authflow.RefreshProfile: appID 为空")
	}

	info, err := callWithComponentToken(ctx, s.comp, "authflow.RefreshProfile 拉授权方账号信息",
		func(ctx context.Context, compToken string) (*wxopen.AuthorizerInfo, error) {
			return s.wx.GetAuthorizerInfo(ctx, compToken, s.componentAppID, appID)
		})
	if err != nil {
		return err
	}

	profile := &authorizer.Profile{
		AppID:         appID,
		AccountType:   info.AccountType,
		NickName:      info.NickName,
		HeadImg:       info.HeadImg,
		UserName:      info.UserName,
		Alias:         info.Alias,
		PrincipalName: info.PrincipalName,
		ServiceType:   info.ServiceType,
		VerifyType:    info.VerifyType,
		FuncIDs:       info.FuncIDs,
		RawInfo:       info.Raw,
	}
	if err := s.store.SaveProfile(ctx, profile); err != nil {
		return fmt.Errorf("authflow.RefreshProfile 落账号信息(%s): %w", appID, err)
	}
	s.logger.Info("authflow: 账号信息已刷新", "appid", appID, "func_count", len(info.FuncIDs))
	return nil
}

// RefreshProfile 供平台对账补齐资料，并纠正重新授权事件丢失造成的状态偏差。
// SetAuthStatus 会刷新 authorized_at，因此只在状态确实不对时写入。
func (s *Service) RefreshProfile(ctx context.Context, appID string) error {
	if err := s.fetchAndSaveProfile(ctx, appID); err != nil {
		return err
	}

	// 放在 SaveProfile 之后读：新建行那条路径已经把状态置成已授权，这里读到的就是最终值。
	cur, err := s.store.GetProfile(ctx, appID)
	if err != nil {
		return fmt.Errorf("authflow.RefreshProfile 回读账号信息(%s): %w", appID, err)
	}
	if cur.AuthStatus != authorizer.AuthStatusAuthorized {
		if err := s.store.SetAuthStatus(ctx, appID, authorizer.AuthStatusAuthorized, time.Now()); err != nil {
			return fmt.Errorf("authflow.RefreshProfile 纠正授权状态(%s): %w", appID, err)
		}
		s.logger.Info("authflow: 对账纠正授权状态为已授权（此前记为已取消，多半是重新授权事件丢失）",
			"appid", appID)
	}

	return nil
}
