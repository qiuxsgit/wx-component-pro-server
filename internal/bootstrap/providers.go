package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/innerapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/reconcile"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

// 五个适配器都遵循同一形状：先取组件，取不到就把 ErrNotInitialized 原样冒泡。
// 正常情况下调用不到那条路径 —— /inner 与 /api/admin/v1 都有前置的就绪门中间件。
// 保留它是因为「门开着但组件没了」这种竞态虽然罕见，静默返回零值会更难查。

type componentTokenAdapter struct{ reg *Registry }

func (a componentTokenAdapter) Token(ctx context.Context) (string, error) {
	c, err := a.reg.Components(ctx)
	if err != nil {
		return "", err
	}
	return c.ComponentToken.Token(ctx)
}

type authorizerTokenAdapter struct{ reg *Registry }

func (a authorizerTokenAdapter) Token(ctx context.Context, appID string) (string, error) {
	c, err := a.reg.Components(ctx)
	if err != nil {
		return "", err
	}
	return c.AuthorizerToken.Token(ctx, appID)
}

func (a authorizerTokenAdapter) Invalidate(ctx context.Context, appID string) error {
	c, err := a.reg.Components(ctx)
	if err != nil {
		return err
	}
	return c.AuthorizerToken.Invalidate(ctx, appID)
}

type authFlowAdapter struct{ reg *Registry }

func (a authFlowAdapter) PreAuthCode(ctx context.Context) (string, error) {
	c, err := a.reg.Components(ctx)
	if err != nil {
		return "", err
	}
	return c.AuthFlow.PreAuthCode(ctx)
}

func (a authFlowAdapter) CompleteAuthorization(ctx context.Context, authCode string) (string, error) {
	c, err := a.reg.Components(ctx)
	if err != nil {
		return "", err
	}
	return c.AuthFlow.CompleteAuthorization(ctx, authCode)
}

// ComponentTokenProvider 返回 /inner 用的服务商令牌提供者。
func (r *Registry) ComponentTokenProvider() innerapi.ComponentTokenProvider {
	return componentTokenAdapter{reg: r}
}

// AuthorizerTokenProvider 返回 /inner 用的授权方令牌提供者。
func (r *Registry) AuthorizerTokenProvider() innerapi.AuthorizerTokenProvider {
	return authorizerTokenAdapter{reg: r}
}

// OAAuthorizerToken reuses the existing authorization token provider.
func (r *Registry) OAAuthorizerToken(ctx context.Context, appID string) (string, error) {
	return r.AuthorizerTokenProvider().Token(ctx, appID)
}

// OAExchangeWebCode uses the same component token lifecycle as the other WeChat adapters.
func (r *Registry) OAExchangeWebCode(ctx context.Context, appID, code string) (wxopen.OfficialIdentity, error) {
	c, err := r.Components(ctx)
	if err != nil {
		return wxopen.OfficialIdentity{}, err
	}
	call := func(ctx context.Context) (wxopen.OfficialIdentity, error) {
		token, err := c.ComponentToken.Token(ctx)
		if err != nil {
			return wxopen.OfficialIdentity{}, err
		}
		return r.wx.OfficialOAuthIdentity(ctx, appID, code, r.ComponentAppID(), token)
	}
	id, err := call(ctx)
	if !errors.Is(err, wxopen.ErrOfficialOAuthComponentToken) {
		return id, err
	}
	if err := c.ComponentToken.Invalidate(ctx); err != nil {
		return wxopen.OfficialIdentity{}, err
	}
	return call(ctx)
}

// AuthFlowProvider 返回 /inner 用的授权链路提供者。
func (r *Registry) AuthFlowProvider() innerapi.AuthFlowProvider {
	return authFlowAdapter{reg: r}
}

// Pipeline 返回当前回调管线；未初始化时返回 nil。
// /wx 的 handler 拿到 nil 时记 Error 并照常回 success —— 微信不能收到非 success。
func (r *Registry) Pipeline() *callback.Pipeline {
	if c := r.cur.Load(); c != nil {
		return c.Pipeline
	}
	return nil
}

// MPDev 返回代小程序开发服务；未初始化时把 ErrNotInitialized 原样冒泡。
func (r *Registry) MPDev(ctx context.Context) (*mpdev.Service, error) {
	c, err := r.Components(ctx)
	if err != nil {
		return nil, err
	}
	return c.MPDev, nil
}

// PreAuthCode 取预授权码，供管理端拼授权页链接用。
func (r *Registry) PreAuthCode(ctx context.Context) (string, error) {
	c, err := r.Components(ctx)
	if err != nil {
		return "", err
	}
	return c.AuthFlow.PreAuthCode(ctx)
}

func (r *Registry) PreAuthCodeExpiry(ctx context.Context) (string, int, error) {
	c, err := r.Components(ctx)
	if err != nil {
		return "", 0, err
	}
	return c.AuthFlow.PreAuthCodeExpiry(ctx)
}

// Exchange shares signed authorization event results with browser claims.
func (r *Registry) Exchange(ctx context.Context, code string) (string, error) {
	c, err := r.Components(ctx)
	if err != nil {
		return "", err
	}
	return c.AuthFlow.Exchange(ctx, code)
}

func (r *Registry) SyncAuthorizedProfile(ctx context.Context, appID string) error {
	c, err := r.Components(ctx)
	if err != nil {
		return err
	}
	return c.AuthFlow.SyncAuthorizedProfile(ctx, appID)
}

func (r *Registry) FastRegisterMiniProgram(ctx context.Context, token, ticket string) (wxopen.FastRegistration, error) {
	return r.wx.FastRegisterMiniProgram(ctx, token, ticket)
}

func (r *Registry) ExchangeExpected(ctx context.Context, code, appID string) (string, error) {
	c, err := r.Components(ctx)
	if err != nil {
		return "", err
	}
	return c.AuthFlow.ExchangeExpected(ctx, code, appID)
}

// Reconcile 走完整条授权方对账，与 admin-cli sync-authorizers 用的是同一套逻辑。
//
// [重要] 「本地有没有」以 refresh_token 是否存在为判据，不是以账号信息行为判据 ——
// 判据接错会把「有凭据、缺账号信息」的商户误报成需要重新授权。
// 该判据由 reconcile.Compare 保证，此处只负责取令牌与传对仓储。
func (r *Registry) Reconcile(ctx context.Context) (*reconcile.Report, error) {
	c, err := r.Components(ctx)
	if err != nil {
		return nil, err
	}
	token, err := c.ComponentToken.Token(ctx)
	if err != nil {
		return nil, fmt.Errorf("bootstrap.Reconcile 取服务商令牌: %w", err)
	}
	// 管理端那颗「对账」按钮是**会写库**的：对完账顺手把两侧都有的账号拉成最新。
	// admin-cli sync-authorizers 走的仍是只读的 reconcile.Run —— 两条入口刻意不同，
	// 命令行那条的定位是「在服务器上看一眼状态」，不该有副作用。
	return reconcile.RunAndBackfill(ctx, r.wx, r.authorizerRepo, c.AuthFlow, token, c.ComponentAppID)
}

// ForceRefreshComponentToken 人工作废服务商令牌并立即重新取号，返回新的过期时刻。
//
// 只返回过期时刻：令牌本身不许穿过这一层 —— 它唯一的调用方是管理端。
func (r *Registry) ForceRefreshComponentToken(ctx context.Context) (time.Time, error) {
	c, err := r.Components(ctx)
	if err != nil {
		return time.Time{}, err
	}
	return c.ComponentToken.ForceRefresh(ctx)
}

// ForceRefreshAuthorizerToken 人工作废某授权方令牌并立即重新取号，返回新的过期时刻。
func (r *Registry) ForceRefreshAuthorizerToken(ctx context.Context, appID string) (time.Time, error) {
	c, err := r.Components(ctx)
	if err != nil {
		return time.Time{}, err
	}
	return c.AuthorizerToken.ForceRefresh(ctx, appID)
}

// mpUserAdapter 实现 innerapi.MPUserProvider：把授权方令牌从调用方隐藏，
// 只暴露 appid + 业务参数。与 Code2Session 是同一形状。
type mpUserAdapter struct{ reg *Registry }

func (a mpUserAdapter) authToken(ctx context.Context, appID string) (string, error) {
	c, err := a.reg.Components(ctx)
	if err != nil {
		return "", err
	}
	return c.AuthorizerToken.Token(ctx, appID)
}

func (a mpUserAdapter) GetUserPhoneNumber(
	ctx context.Context, appID, code string,
) (*wxopen.PhoneInfo, error) {
	token, err := a.authToken(ctx, appID)
	if err != nil {
		return nil, err
	}
	return a.reg.wx.GetUserPhoneNumber(ctx, token, code)
}

func (a mpUserAdapter) GetUserEncryptKey(
	ctx context.Context, appID, openID, signature, sigMethod string,
) ([]wxopen.UserEncryptKey, error) {
	token, err := a.authToken(ctx, appID)
	if err != nil {
		return nil, err
	}
	return a.reg.wx.GetUserEncryptKey(ctx, token, openID, signature, sigMethod)
}

// MPUserProvider 返回 /inner 用的代小程序用户信息提供者。
func (r *Registry) MPUserProvider() innerapi.MPUserProvider { return mpUserAdapter{reg: r} }

// InvalidateOAToken refreshes on the same replica that discards the rejected token.
func (r *Registry) InvalidateOAToken(ctx context.Context, appID string) error {
	_, err := r.ForceRefreshAuthorizerToken(ctx, appID)
	return err
}

func (r *Registry) OpenAccountClient() *wxopen.Client { return r.wx }
