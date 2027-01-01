package bootstrap

import (
	"context"
	"fmt"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authflow"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/component"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/config"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpfiling"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpregistration"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaclient"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tokenaudit"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxcrypto"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

// build 用凭据构造全部运行时组件。任一步失败即整体失败，不返回半成品。
func (r *Registry) build(cred config.ComponentConfig) (*Components, error) {
	crypto, err := wxcrypto.New(cred.Token, cred.EncodingAESKey, cred.AppID)
	if err != nil {
		return nil, fmt.Errorf("bootstrap.build 构造 wxcrypto: %w", err)
	}

	componentTokenSvc := component.NewTokenService(
		r.componentRepo, r.mc, r.wx, cred, r.logger, r.componentFetchHook(cred.AppID))
	authorizerTokenSvc := authorizer.NewTokenService(
		r.authorizerRepo, r.mc, r.wx, componentTokenSvc, cred.AppID, r.logger, r.authorizerFetchHook())
	authflowSvc := authflow.NewService(r.wx, componentTokenSvc, r.authorizerRepo, cred.AppID, r.logger, r.mc)
	if r.Registration != nil {
		authflowSvc.RecoverRegistration = r.Registration.RecoverAuthorized
	}
	pipeline := callback.NewPipeline(callback.PipelineDeps{
		Crypto:            crypto,
		ReplyReleaseCheck: authflowSvc.ReplyReleaseCheck,
		TenantOf:          r.authorizerRepo.TenantOf,
		Repo:              r.callbackRepo,
		MC:                r.mc,
		Logger:            r.logger,
	})

	mpdevSvc := mpdev.NewService(mpdev.Deps{
		Subscribe:          r.wx,
		InvalidateToken:    authorizerTokenSvc.Invalidate,
		Cache:              r.mc,
		Wx:                 r.wx,
		ComponentToken:     componentTokenSvc,
		AuthToken:          authorizerTokenSvc,
		Versions:           r.mpVersionRepo,
		ScreenshotBinding:  r.mpVersionRepo.ScreenshotBinding,
		Screenshots:        r.mpVersionRepo,
		ScreenshotMaterial: r.wx.GetOfficialMaterial,
		ScreenshotFiles: func(ctx context.Context) (mpdev.ScreenshotFiles, error) {
			return r.files.Storage(ctx)
		},
		Profiles:    r.authorizerRepo,
		ProfileData: r.authorizerRepo,
		// 提审、撤回成功后的自定义事件经管线落流水并下推。
		Events: pipeline,
		Logger: r.logger,
	})

	// [重要] 全部 Register 必须在这里完成。管线一旦被 /wx 拿到就开始收事件，
	// 那时再补注册会漏掉窗口期内到达的推送。
	filing := mpfiling.NewService(r.filingLibrary, r.wx, authorizerTokenSvc.Token, r.filingPhone)
	filing.Register(pipeline)
	pipeline.Register(mpregistration.NotifyRegistration, r.Registration)
	pipeline.Register(
		callback.InfoTypeComponentVerifyTicket,
		component.NewTicketHandler(r.componentRepo, r.mc, cred.AppID, r.logger),
	)
	pipeline.Register(callback.InfoTypeAuthorized, authflow.NewAuthorizedHandler(authflowSvc, r.logger))
	pipeline.Register(callback.InfoTypeUpdateAuthorized, authflow.NewUpdateAuthorizedHandler(authflowSvc, r.logger))
	pipeline.Register(callback.InfoTypeUnauthorized, authflow.NewUnauthorizedHandler(r.authorizerRepo, r.logger))
	// 代码审核结果走**授权方**回调（MsgType=event + Event），与上面四个按 InfoType
	// 分类的服务商全局事件是两个命名空间，故用 RegisterEvent。
	// 本地更新 mp_version 之后还要按该授权方的事件下推配置转发给下游，
	// 下游据此开关业务入口（下推直连已关闭，审核结果只到服务商）。
	pipeline.RegisterEventAndForward(callback.EventWeappAuditSuccess, mpdev.NewAuditSuccessHandler(mpdevSvc, r.logger))
	pipeline.RegisterEventAndForward(callback.EventWeappAuditFail, mpdev.NewAuditFailHandler(mpdevSvc, r.logger))
	pipeline.RegisterEventAndForward(callback.EventWeappAuditDelay, mpdev.NewAuditDelayHandler(mpdevSvc, r.logger))
	if r.oa != nil {
		pipeline.RegisterEventAndForward(callback.EventPublishJobFinish, r.oa)
		pipeline.RegisterEventAndForward(callback.EventMassSendJobFinish, r.oa)
	}

	// OA handles follower events and reply matching. The provider owns downstream delivery.
	if r.forwarder != nil {
		var fallback callback.ReplyingHandler = r.forwarder
		if r.oa != nil {
			fallback = oaclient.Delivery{OA: r.oa, Accounts: r.authorizerRepo, Next: r.forwarder}
		}
		pipeline.SetAuthorizerFallback(fallback)
	}

	return &Components{
		ComponentAppID:  cred.AppID,
		Crypto:          crypto,
		Pipeline:        pipeline,
		ComponentToken:  componentTokenSvc,
		AuthorizerToken: authorizerTokenSvc,
		AuthFlow:        authflowSvc,
		MPDev:           mpdevSvc,
		MPFiling:        filing,
	}, nil
}

// componentFetchHook / authorizerFetchHook 把「本服务向微信取了一次号」记进审计。
//
// caller 恒为 system：这条记录的主体是本服务自己，与「下游来申请」是两类事件。
// 管理员点一次作废因此会落两行 —— 一行 ActionForceRefresh 记「谁申请了作废」，
// 一行 ActionFetch 记「令牌确实重取了」，两者可能一成一败。
//
// [重要] 回调在刷新锁持有期间被同步调用，所以这里只能做非阻塞的事。
// tokenaudit 的 Record 正是如此（队列满就丢），别往里加任何打 DB/网络的东西。
func (r *Registry) componentFetchHook(componentAppID string) component.RefreshHook {
	return func(_ time.Time, err error) {
		r.recordFetch(tokenaudit.TokenComponent, componentAppID, err)
	}
}

func (r *Registry) authorizerFetchHook() authorizer.RefreshHook {
	return func(appID string, _ time.Time, err error) {
		r.recordFetch(tokenaudit.TokenAuthorizer, appID, err)
	}
}

// recordFetch 落一条取号留痕。
//
// fail_reason 直接用 err.Error()：pkg/wxopen 的传输层已经剥掉了 *url.Error 里
// 带凭据的完整 URL，其余错误文本与既有日志同源，不会比日志多暴露任何东西。
func (r *Registry) recordFetch(kind tokenaudit.TokenKind, appID string, err error) {
	rec := tokenaudit.Record{
		Caller:      tokenaudit.CallerSystemName,
		CallerKind:  tokenaudit.CallerSystem,
		TokenKind:   kind,
		TargetAppID: appID,
		Action:      tokenaudit.ActionFetch,
	}
	if err != nil {
		rec.ResultCode = tokenaudit.ResultCodeFetchFailed
		rec.FailReason = err.Error()
	}
	r.tokenAudit.Record(rec)
}

// Code2Session 实现 innerapi.SessionProvider。
//
// 它从 cmd/server/main.go 的 wxSessionProvider 搬过来：把 component_access_token
// 与 component_appid 从调用方隐藏，只暴露 authorizerAppID/jsCode。
// 现在必须住在这里，因为它依赖的两样东西都是初始化后才有的。
func (r *Registry) Code2Session(ctx context.Context, authorizerAppID, jsCode string) (*wxopen.SessionResult, error) {
	c, err := r.Components(ctx)
	if err != nil {
		return nil, err
	}
	compToken, err := c.ComponentToken.Token(ctx)
	if err != nil {
		return nil, fmt.Errorf("bootstrap.Code2Session 取服务商令牌: %w", err)
	}
	return r.wx.JsCode2Session(ctx, compToken, c.ComponentAppID, authorizerAppID, jsCode)
}
