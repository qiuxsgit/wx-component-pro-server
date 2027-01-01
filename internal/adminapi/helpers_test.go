package adminapi_test

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/aicredit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/bootstrap"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/component"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/dispatch"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpversion"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaclient"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/reconcile"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/setup"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tokenaudit"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

// setupTokenKey 与 internal/setup 的 tokenCacheKey 同值。那个常量未导出，
// 测试只能自己写一份；写错的后果仅是 fakeSetup 读不到摘要（一律判失败），
// 不会让任何用例假绿。
const setupTokenKey = "wxcp:setup:token"

// 管理员会话的测试固定值。会话 ID 本该由 Store.Create 随机生成，测试改为
// 直接把 (前缀+固定 ID → 主体) 预置进缓存 —— 与上面预置 setup token 摘要
// 同一手法，好处是 doAuthed 不必先跑一遍登录就能带上有效会话。
const (
	testAdminSessionPrefix = "test:adminsess:"
	testAdminSessionID     = "test-admin-session"
	testAdminSubject       = "admin"
)

// testComponentAppID 是 fake 服务商 appid。
const testComponentAppID = "wxcomponent00000"

// testMaxPageSize 与 adminapi 的 maxPageSize 同值。那个常量未导出，
// 测试只能按契约写一份 —— fakeCallbacks 靠它把「limit 没夹住」变成显式失败。
const testMaxPageSize = 200

// testEnv 描述一次测试要造出的世界。
type testEnv struct {
	oplog      oplog.Writer
	profiles   *authorizer.Repository
	tenants    *tenant.Repository
	oaMessages *oaclient.Client
	// initialized 决定 fakeSetup 表现为「已初始化」还是「等待初始化」。
	initialized bool
	// setupToken 是有效的初始 token 明文；非空时其 SHA-256 摘要会预置进缓存。
	setupToken       string
	setupCompleteErr error
	// adminUser / adminPasswrd 是库里唯一那个管理员账号；adminUser 为空表示库里没有账号。
	adminUser    string
	adminPasswrd string
	adminRole    adminuser.Role

	// loggedIn 为真时预置一条管理员会话，doAuthed 发出的请求即可通过鉴权。
	loggedIn bool
	// authorizers 是 fake 仓储里的授权方。
	authorizers []*authorizer.Profile
	// callbackEvents 是 fake 仓储里的回调流水，供 platform 相关用例注入。
	callbackEvents []*callback.Event
	// accessToken / refreshToken 是「绝不该出现在响应里」的凭据值。
	//
	// [重要] 它们不是摆设：accessToken 会成为 fake 服务商凭据的 Secret.Value，
	// 两者还会一起写进每个 Profile.RawInfo（微信 api_get_authorizer_info 的原文
	// 快照里真的带 authorizer_access_token / authorizer_refresh_token）。
	// 这样 TestAuthorizerResponsesNeverContainTokens 扫的是真有凭据可泄露的世界，
	// 而不是一堆零值。
	accessToken  string
	refreshToken string

	// replayerErr 非空时，fakeRegistry.Replayer 直接返回它，用于模拟「已初始化
	// 但取回调管线仍失败」这类服务端故障（读库失败、主密钥轮换导致装配失败……），
	// 与「未初始化」返回的 bootstrap.ErrNotInitialized 区分开 —— handler 必须把
	// 前者转 500、后者转 409，不能一律 409。
	replayerErr error
	replayErr   error

	// mpdev / report 让用例注入代小程序与对账的 fake 行为。
	mpdev  *fakeMPDev
	report *reconcile.Report

	// readyErr 非空时，fakeRegistry.Ready 直接返回它。用于让 auth 分组的就绪门
	// 走「服务端故障」那一支（500）而不是「未初始化」那一支（403）。
	readyErr error

	// tokens 驱动并记录两个令牌刷新端点。用例自己造一个塞进来，事后据它断言。
	tokens *fakeTokens

	// endpoints 驱动并记录四个事件下推配置端点。留空即「该授权方未配置下推」。
	endpoints *fakeEndpoints

	// tokenAudit 是审计流水的读侧 fake；留空即空表。
	tokenAudit *fakeTokenAudit
	// auditSink 收写侧留痕，用例据它断言两个作废端点有没有记账。
	auditSink     *auditSink
	aiCredits     *aicredit.Repository
	mcpTokens     adminapi.MCPTokenManager
	approvalDB    *sql.DB
	approvalCache cache.Cache
}

// fakeTokenAudit 顶替 *tokenaudit.Repository 的读侧。
//
// List 在 limit 越界时显式报错，理由同 fakeCallbacks.List：
// 真实仓储对越界 limit 不报错，不这么写夹取值就等于没被测到。
type fakeTokenAudit struct {
	items []*tokenaudit.Item
	// lastFilter 留给断言：时间段默认值与各筛选项是否真的传到了仓储。
	lastFilter tokenaudit.ListFilter
}

func (f *fakeTokenAudit) List(_ context.Context, filter tokenaudit.ListFilter) ([]*tokenaudit.Item, error) {
	f.lastFilter = filter
	if filter.Limit <= 0 || filter.Limit > testMaxPageSize {
		return nil, fmt.Errorf("fakeTokenAudit.List: limit=%d 越界，handler 未夹取值", filter.Limit)
	}
	return f.items, nil
}

func (f *fakeTokenAudit) CountByFilter(_ context.Context, _ tokenaudit.ListFilter) (int, error) {
	return len(f.items), nil
}

// auditSink 同步收下写侧留痕。handler 测试不需要异步管道。
type auditSink struct{ got []tokenaudit.Record }

func (s *auditSink) Record(r tokenaudit.Record) { s.got = append(s.got, r) }

// testTokenExpiresAt 是 fake 令牌刷新返回的过期时刻，取固定值便于断言。
var testTokenExpiresAt = time.Date(2026, 8, 16, 12, 0, 0, 0, time.UTC)

// fakeTokens 顶替 bootstrap 那两个 ForceRefresh*。
//
// err 非空时两个方法都返回它，用于驱动 tokenFail 的各条分流
// （ticket 未就绪 / 需重新授权 / 微信拒绝 / 未知故障）；
// lastAppID 记下 handler 究竟把哪个路径参数传了下来。
type fakeTokens struct {
	err       error
	lastAppID string
}

// fakeSetup 顶替 *setup.Service，行为与真实实现同构：
// 已初始化时 Unlock / Complete 一律返回 ErrAlreadyInitialized（否则测不出 404 分支），
// 未初始化时 Unlock 走「读缓存里的摘要 + 常数时间比对」这条真实路径。
type fakeSetup struct {
	mc          cache.Cache
	initialized bool
	completeErr error
}

func (f *fakeSetup) Initialized(context.Context) bool { return f.initialized }

func (f *fakeSetup) Unlock(ctx context.Context, token string) error {
	if f.initialized {
		return setup.ErrAlreadyInitialized
	}
	digest, ok, err := f.mc.Get(ctx, setupTokenKey)
	if err != nil {
		return err
	}
	if !ok || !setup.TokenMatches(digest, token) {
		return setup.ErrBadSetupToken
	}
	return nil
}

func (f *fakeSetup) Complete(_ context.Context, in setup.CompleteInput) error {
	if f.initialized {
		return setup.ErrAlreadyInitialized
	}
	if f.completeErr != nil {
		return f.completeErr
	}
	// 与真实实现一致：密码长度不合格是 400 分支，靠原样上抛的哨兵表达。
	// 上下限都要有 —— 超上限是 bcrypt 的硬约束，漏掉它就会落进 default 分支变 500。
	if len(in.Password) < adminuser.MinPasswordLen {
		return adminuser.ErrPasswordTooShort
	}
	if len(in.Password) > adminuser.MaxPasswordLen {
		return adminuser.ErrPasswordTooLong
	}
	f.initialized = true
	return nil
}

// fakeUsers 提供既有接口测试用的登录账号；账号管理端点另用真实仓储集成测试。
// 密码存的是真实 bcrypt 哈希，登录路径上跑的是货真价实的 adminuser.VerifyPassword。
type fakeUsers struct {
	adminapi.UserStore
	username string
	hash     string
	role     adminuser.Role
}

func (f *fakeUsers) GetByUsername(_ context.Context, username string) (*adminuser.User, error) {
	if f.username == "" || username != f.username {
		return nil, adminuser.ErrNotFound
	}
	return &adminuser.User{ID: 1, Status: 1, Username: f.username, PasswordHash: f.hash, Role: f.role}, nil
}

func (f *fakeUsers) GetByID(ctx context.Context, id int64) (*adminuser.User, error) {
	if id != 1 {
		return nil, adminuser.ErrNotFound
	}
	return f.GetByUsername(ctx, f.username)
}

func (f *fakeUsers) TouchLogin(_ context.Context, _ int64, _ string) error { return nil }

// fakeAuthorizers 顶替 *authorizer.Repository 的只读部分。
type fakeAuthorizers struct{ profiles []*authorizer.Profile }

func (f *fakeAuthorizers) ListPlatformSummaries(context.Context, *int64, bool) ([]authorizer.PlatformSummary, error) {
	out := []authorizer.PlatformSummary{}
	for _, p := range f.profiles {
		out = append(out, authorizer.PlatformSummary{Summary: authorizer.Summary{AppID: p.AppID, AccountType: p.AccountType, NickName: p.NickName, HeadImg: p.HeadImg, AuthStatus: p.AuthStatus}})
	}
	return out, nil
}

func (f *fakeAuthorizers) GetProfile(_ context.Context, appID string) (*authorizer.Profile, error) {
	for _, p := range f.profiles {
		if p.AppID == appID {
			return p, nil
		}
	}
	return nil, authorizer.ErrNotFound
}

// fakeCallbacks 顶替 *callback.Repository。
type fakeCallbacks struct{ events []*callback.Event }

// List 在 limit 越界时显式报错。
//
// [重要] 真实仓储遇到 Limit=0 只会静默返回空页、遇到 Limit=99999 会照单全收，
// 两种都不报错 —— 那样 TestCallbackEventsListClampsLimit 就只是在测「有没有 200」。
// 这里把「handler 没夹住」变成 500，夹取值才真的被测到。
func (f *fakeCallbacks) List(_ context.Context, filter callback.ListFilter) ([]*callback.Event, error) {
	if filter.Limit <= 0 || filter.Limit > testMaxPageSize {
		return nil, fmt.Errorf("fakeCallbacks.List: limit=%d 越界，handler 未夹取值", filter.Limit)
	}
	return f.events, nil
}

func (f *fakeCallbacks) CountByFilter(_ context.Context, _ callback.ListFilter) (int, error) {
	return len(f.events), nil
}

func (f *fakeCallbacks) GetFiltered(_ context.Context, id int64, _ callback.ListFilter) (*callback.Event, error) {
	for _, e := range f.events {
		if e.ID == id {
			return e, nil
		}
	}
	return nil, callback.ErrEventNotFound
}

func (f *fakeCallbacks) MarkProcessed(ctx context.Context, id int64, status int8, detail string) error {
	e, err := f.GetFiltered(ctx, id, callback.ListFilter{})
	if err != nil {
		return err
	}
	e.ProcessStatus, e.ProcessError = status, detail
	return nil
}

// fakeSecrets 顶替 *component.Repository。
//
// 两种 kind 都回同一个标记值：platform/status 只该回「有没有 / 什么时候 / 还剩多久」，
// 任何一处把 Secret.Value 带出去都会命中守门断言。
type fakeSecrets struct {
	value     string
	updatedAt time.Time
	expiresAt *time.Time
}

func (f *fakeSecrets) Get(_ context.Context, _, kind string) (*component.Secret, error) {
	switch kind {
	case component.KindVerifyTicket:
		return &component.Secret{
			ComponentAppID: testComponentAppID,
			Kind:           kind,
			Value:          f.value,
			UpdatedAt:      f.updatedAt,
			CreatedAt:      f.updatedAt,
		}, nil
	case component.KindAccessToken:
		return &component.Secret{
			ComponentAppID: testComponentAppID,
			Kind:           kind,
			Value:          f.value,
			ExpiresAt:      f.expiresAt,
			UpdatedAt:      f.updatedAt,
			CreatedAt:      f.updatedAt,
		}, nil
	}
	return nil, component.ErrNotFound
}

// fakeReplayer 顶替 *callback.Pipeline。
type fakeReplayer struct {
	err error
	// 记下最后一次拿到的 source / eventID：handler 必须把它们从流水行原样带下去，
	// 否则授权方的未注册报文到不了下推转发器。
	lastSource  int8
	lastEventID int64
}

func (f *fakeReplayer) ReplayEvent(_ context.Context, e *callback.Event, _ *int64) error {
	f.lastSource = e.Source
	f.lastEventID = e.ID
	return f.err
}

// fakeEndpoints 顶替 dispatch.Service。默认「未配置」。
type fakeEndpoints struct {
	ep        *dispatch.Endpoint
	saveErr   error
	rotateErr error
	deleteErr error

	lastURL           string
	lastEnabled       bool
	allowPrivateCalls int
	rotateCalls       int
	deleteCalls       int
}

func (f *fakeEndpoints) GetForTenant(ctx context.Context, _ int64, app string) (*dispatch.Endpoint, error) {
	return f.Get(ctx, app)
}
func (f *fakeEndpoints) Get(context.Context, string) (*dispatch.Endpoint, error) {
	if f.ep == nil {
		return nil, dispatch.ErrNoEndpoint
	}
	return f.ep, nil
}

func (f *fakeEndpoints) SaveAllowPrivate(ctx context.Context, appID, rawURL string, enabled bool) (*dispatch.SaveResult, error) {
	f.allowPrivateCalls++
	return f.Save(ctx, appID, rawURL, enabled)
}

func (f *fakeEndpoints) SaveForTenant(ctx context.Context, _ int64, appID, rawURL string, enabled bool) (*dispatch.SaveResult, error) {
	if err := dispatch.ValidatePublicURL(rawURL); err != nil {
		return nil, err
	}
	return f.Save(ctx, appID, rawURL, enabled)
}

func (f *fakeEndpoints) RotateForTenant(ctx context.Context, _ int64, app string) (string, error) {
	return f.RotateSecret(ctx, app)
}
func (f *fakeEndpoints) DeleteForTenant(ctx context.Context, _ int64, app string) error {
	return f.Delete(ctx, app)
}

func (f *fakeEndpoints) Save(_ context.Context, appID, rawURL string, enabled bool) (*dispatch.SaveResult, error) {
	if f.saveErr != nil {
		return nil, f.saveErr
	}
	if err := dispatch.ValidateURL(rawURL); err != nil {
		return nil, err
	}
	f.lastURL, f.lastEnabled = rawURL, enabled

	created := f.ep == nil
	f.ep = &dispatch.Endpoint{
		AuthorizerAppID: appID,
		URL:             rawURL,
		Secret:          dispatch.MaskSecret(testEndpointSecret),
		Enabled:         enabled,
	}
	out := &SaveResultAlias{Endpoint: f.ep, Created: created}
	if created {
		out.Secret = testEndpointSecret
	}
	return out, nil
}

func (f *fakeEndpoints) RotateSecret(context.Context, string) (string, error) {
	f.rotateCalls++
	if f.rotateErr != nil {
		return "", f.rotateErr
	}
	if f.ep == nil {
		return "", dispatch.ErrNoEndpoint
	}
	return testEndpointSecret, nil
}

func (f *fakeEndpoints) Delete(context.Context, string) error {
	f.deleteCalls++
	if f.deleteErr != nil {
		return f.deleteErr
	}
	if f.ep == nil {
		return dispatch.ErrNoEndpoint
	}
	f.ep = nil
	return nil
}

// SaveResultAlias 只是让上面的构造读起来短一点，语义完全等同 dispatch.SaveResult。
type SaveResultAlias = dispatch.SaveResult

// testEndpointSecret 是 fake 恒定返回的明文密钥，形状与真的一致（wxc_ep_ + 64 hex）。
const testEndpointSecret = "wxc_ep_" +
	"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// fakeRegistry 顶替 bootstrap 装配出来的 adminapi.Registry。
type fakeRegistry struct {
	authorizers *fakeAuthorizers
	callbacks   *fakeCallbacks
	secrets     *fakeSecrets
	replayer    *fakeReplayer
	appID       string
	initialized bool
	// replayerErr / readyErr 见 testEnv 同名字段的注释。
	replayerErr error
	readyErr    error

	mpdev        *fakeMPDev
	report       *reconcile.Report
	preAuthErr   error
	reconcileErr error

	tokens     *fakeTokens
	endpoints  *fakeEndpoints
	tokenAudit *fakeTokenAudit
}

func (f *fakeRegistry) AuthorizerRepo() adminapi.AuthorizerStore     { return f.authorizers }
func (f *fakeRegistry) CallbackRepo() adminapi.CallbackStore         { return f.callbacks }
func (f *fakeRegistry) ComponentRepo() adminapi.ComponentSecretStore { return f.secrets }
func (f *fakeRegistry) TokenAuditRepo() adminapi.TokenAuditStore     { return f.tokenAudit }
func (f *fakeRegistry) ComponentAppID() string                       { return f.appID }
func (f *fakeRegistry) Initialized() bool                            { return f.initialized }

// Ready 与真实的 bootstrap.Registry.Ready 同构：
//   - readyErr 非空 → 服务端故障（读库失败、主密钥解不开密文），就绪门应转 500
//   - 未初始化 → bootstrap.ErrNotInitialized，就绪门应转 403
func (f *fakeRegistry) Ready(context.Context) error {
	if f.readyErr != nil {
		return f.readyErr
	}
	if !f.initialized {
		return bootstrap.ErrNotInitialized
	}
	return nil
}

// Replayer 与真实实现同构：
//   - replayerErr 非空 → 模拟「已初始化但装配仍失败」的服务端故障，handler 应转 500
//   - 未初始化 → 返回 bootstrap.ErrNotInitialized，handler 应转 409
func (f *fakeRegistry) Replayer(context.Context) (adminapi.Replayer, error) {
	if f.replayerErr != nil {
		return nil, f.replayerErr
	}
	if !f.initialized {
		return nil, bootstrap.ErrNotInitialized
	}
	return f.replayer, nil
}

// fakePinger 顶替 *sql.DB 的探活。
type fakePinger struct{ err error }

func (f *fakePinger) PingContext(context.Context) error { return f.err }

// sampleAuthorizers 造一个已授权的小程序授权方。
// RawInfo 留空，由 newTestRouter 按 env 里的凭据值填 —— 见 testEnv 的注释。
func sampleAuthorizers() []*authorizer.Profile {
	at := time.Date(2026, 8, 1, 10, 0, 0, 0, time.UTC)
	return []*authorizer.Profile{{
		ID:            1001,
		AppID:         "wx1234567890abcdef",
		AccountType:   2,
		NickName:      "测试小程序",
		HeadImg:       "https://example.com/head.png",
		UserName:      "gh_testaccount",
		Alias:         "test_alias",
		PrincipalName: "测试主体",
		ServiceType:   2,
		VerifyType:    0,
		FuncIDs:       []int{1, 15, 18},
		AuthStatus:    authorizer.AuthStatusAuthorized,
		AuthorizedAt:  &at,
		CreatedAt:     at,
		UpdatedAt:     at,
	}}
}

// rawInfoWithTokens 造一份带凭据的微信原文快照，形状照抄 api_get_authorizer_info。
func rawInfoWithTokens(accessToken, refreshToken string) []byte {
	return fmt.Appendf(nil,
		`{"authorization_info":{"authorizer_access_token":%q,"authorizer_refresh_token":%q}}`,
		accessToken, refreshToken)
}

// doAnon 不带任何 Cookie 发请求，用于验会话门本身。
func doAnon(r *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// doAuthed 带上有效管理员会话 Cookie 发请求。
func doAuthed(r *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	return doWithCookie(r, method, path, body,
		&http.Cookie{Name: adminsession.CookieAdmin, Value: testAdminSessionID})
}

// newTestRouter 装出一个只挂了 /api/admin/v1 的引擎。
//
// 缓存只造一个：生产里 setup token、管理员会话、setup 会话本就共用同一个 Redis，
// 三者靠 key 前缀隔离。测试沿用同一套隔离方式，才测得出前缀是否真的隔离。
func newTestRouter(t *testing.T, env testEnv) *gin.Engine {
	t.Helper()

	mc := env.approvalCache
	if mc == nil {
		mc = cache.NewLocal()
	}
	if env.setupToken != "" {
		// internal/setup 存的是摘要而非原值，预置时必须一致。
		if err := mc.Set(context.Background(), setupTokenKey, setup.HashToken(env.setupToken), time.Hour); err != nil {
			t.Fatalf("预置初始 token 摘要失败: %v", err)
		}
	}

	if env.loggedIn {
		// Store 存的就是「键=前缀+会话 ID，值=主体」，预置一条即等价于登录过。
		if err := mc.Set(context.Background(),
			testAdminSessionPrefix+testAdminSessionID, testAdminSubject, adminsession.TTLAdmin); err != nil {
			t.Fatalf("预置管理员会话失败: %v", err)
		}
	}

	role := env.adminRole
	if role == "" {
		role = adminuser.RoleAdmin
	}
	users := &fakeUsers{username: env.adminUser, role: role}
	if env.loggedIn && users.username == "" {
		users.username = testAdminSubject
	}
	if env.adminUser != "" {
		hash, err := adminuser.HashPassword(env.adminPasswrd)
		if err != nil {
			t.Fatalf("造管理员密码哈希失败: %v", err)
		}
		users.hash = hash
	}

	// 把凭据值真的塞进内部结构体：Profile.RawInfo 是微信原文快照，
	// 生产里它确实带着 authorizer_access_token / authorizer_refresh_token。
	for _, p := range env.authorizers {
		p.RawInfo = rawInfoWithTokens(env.accessToken, env.refreshToken)
	}

	if env.tokens == nil {
		env.tokens = &fakeTokens{}
	}
	if env.tokenAudit == nil {
		env.tokenAudit = &fakeTokenAudit{}
	}
	if env.auditSink == nil {
		env.auditSink = &auditSink{}
	}

	expiresAt := time.Now().Add(time.Hour)
	reg := &fakeRegistry{
		authorizers: &fakeAuthorizers{profiles: env.authorizers},
		callbacks:   &fakeCallbacks{events: env.callbackEvents},
		secrets: &fakeSecrets{
			value:     env.accessToken,
			updatedAt: time.Now().Add(-time.Minute),
			expiresAt: &expiresAt,
		},
		replayer:    &fakeReplayer{err: env.replayErr},
		appID:       testComponentAppID,
		initialized: env.initialized,
		replayerErr: env.replayerErr,
		readyErr:    env.readyErr,
		mpdev:       env.mpdev,
		report:      env.report,
		tokens:      env.tokens,
		endpoints:   env.endpoints,
		tokenAudit:  env.tokenAudit,
	}

	api := adminapi.New(adminapi.Deps{
		Oplog:             env.oplog,
		Profiles:          env.profiles,
		Tenants:           env.tenants,
		OAMessages:        env.oaMessages,
		Setup:             &fakeSetup{mc: mc, initialized: env.initialized, completeErr: env.setupCompleteErr},
		Users:             users,
		Registry:          reg,
		AdminSession:      adminsession.NewStore(mc, testAdminSessionPrefix, adminsession.TTLAdmin),
		SetupSession:      adminsession.NewStore(mc, "test:setupsess:", adminsession.TTLSetup),
		MC:                mc,
		DB:                &fakePinger{},
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		TokenAudit:        env.auditSink,
		OfficialAICredits: env.aiCredits,
		MCPTokens:         env.mcpTokens,
		DashboardDB:       env.approvalDB,
	})

	r := gin.New()
	api.Register(r.Group("/api/admin/v1"))
	return r
}

// fakeMPDev 顶替 mpdev.Service。默认全部成功、返回零值；
// 用例只覆盖自己关心的那一两个字段。
type fakeMPDev struct {
	adminapi.ScreenshotService
	adminapi.SubscribeService
	adminapi.MPProfileService
	businessWrite func(appID, action string, domains []string) error

	slots       *mpdev.Slots
	versions    []*mpversion.Version
	total       int
	commitErr   error
	auditErr    error
	withdrawErr error
	releaseErr  error
	revertErr   error
	qrcode      []byte
	qrErr       error
	domains     *mpdev.DomainSettings
	privacy     *wxopen.PrivacySetting
	drafts      []wxopen.TemplateDraft
	templates   []wxopen.Template
	addErr      error
	deleteErr   error
	afterDelete func()
	onAdd       func(context.Context) error
	addCalls    int

	// 记录调用参数，供断言。
	lastCommit         mpdev.CommitInput
	lastAudit          mpdev.AuditInput
	lastRevert         string
	lastAddDraft       int64
	lastDeleteID       int64
	lastDomainAc       string
	lastPrivacy        []wxopen.PrivacySettingItem
	lastPrivacyVersion int
}

func (f *fakeMPDev) Slots(context.Context, string) (*mpdev.Slots, error) {
	if f.slots != nil {
		return f.slots, nil
	}
	return &mpdev.Slots{}, nil
}

func (f *fakeMPDev) ListVersions(context.Context, string, bool, int, int) ([]*mpversion.Version, int, error) {
	return f.versions, f.total, nil
}

func (f *fakeMPDev) Commit(_ context.Context, _ string, in mpdev.CommitInput) (*mpversion.Version, error) {
	f.lastCommit = in
	if f.commitErr != nil {
		return nil, f.commitErr
	}
	return &mpversion.Version{ID: 1, Stage: mpversion.StageCommitted, UserVersion: in.UserVersion}, nil
}

func (f *fakeMPDev) QRCode(context.Context, string, string) ([]byte, string, error) {
	if f.qrErr != nil {
		return nil, "", f.qrErr
	}
	return f.qrcode, "image/jpeg", nil
}

func (f *fakeMPDev) SubmitAudit(_ context.Context, _ string, in mpdev.AuditInput) (*mpversion.Version, error) {
	f.lastAudit = in
	if f.auditErr != nil {
		return nil, f.auditErr
	}
	return &mpversion.Version{ID: 2, Stage: mpversion.StageAuditing, AuditID: 99}, nil
}

func (f *fakeMPDev) WithdrawAudit(context.Context, string) (*mpversion.Version, error) {
	if f.withdrawErr != nil {
		return nil, f.withdrawErr
	}
	return &mpversion.Version{ID: 2, Stage: mpversion.StageCommitted, AuditID: 99}, nil
}

func (f *fakeMPDev) SetAutoRelease(_ context.Context, _ string, id, auditID int64, enabled bool) (*mpversion.Version, error) {
	return &mpversion.Version{ID: id, AuditID: auditID, AutoRelease: enabled, AutoReleaseStatus: mpversion.AutoNone}, nil
}

func (f *fakeMPDev) Release(context.Context, string, int64, int64) (*mpversion.Version, error) {
	if f.releaseErr != nil {
		return nil, f.releaseErr
	}
	return &mpversion.Version{ID: 3, Stage: mpversion.StageReleased}, nil
}

func (f *fakeMPDev) HistoryVersions(context.Context, string) ([]wxopen.HistoryVersion, error) {
	return []wxopen.HistoryVersion{{UserVersion: "1.0", CommitTime: 100}}, nil
}

func (f *fakeMPDev) Revert(_ context.Context, _, appVersion string) error {
	f.lastRevert = appVersion
	return f.revertErr
}

func (f *fakeMPDev) SyncFromWeixin(context.Context, string) (*mpdev.SyncResult, error) {
	return &mpdev.SyncResult{}, nil
}

func (*fakeMPDev) BusinessDomains(context.Context, string) (*wxopen.BusinessDomainSettings, error) {
	return &wxopen.BusinessDomainSettings{Effective: []string{}}, nil
}

func (f *fakeMPDev) ChangeBusinessDomains(_ context.Context, appID, action string, domains []string) error {
	return f.businessWrite(appID, action, domains)
}

func (f *fakeMPDev) Domains(context.Context, string) (*mpdev.DomainSettings, error) {
	if f.domains != nil {
		return f.domains, nil
	}
	return &mpdev.DomainSettings{Configured: &wxopen.Domains{}}, nil
}

func (f *fakeMPDev) SetDomains(_ context.Context, _, action string, d wxopen.Domains) (*wxopen.Domains, error) {
	f.lastDomainAc = action
	return &d, nil
}

func (f *fakeMPDev) Privacy(_ context.Context, _ string, version int) (*wxopen.PrivacySetting, error) {
	f.lastPrivacyVersion = version
	if f.privacy != nil {
		return f.privacy, nil
	}
	return &wxopen.PrivacySetting{}, nil
}

func (f *fakeMPDev) UploadPrivacyFile(_ context.Context, _, _ string, _ io.Reader, canWrite func() bool) (string, error) {
	if !canWrite() {
		return "", mpdev.ErrPrivacyWriteDenied
	}
	return "file-1", nil
}

func (f *fakeMPDev) SetPrivacy(
	_ context.Context, _ string, _ wxopen.PrivacyOwnerSetting, items []wxopen.PrivacySettingItem, canWrite func() bool,
) (*wxopen.PrivacySetting, error) {
	if !canWrite() {
		return nil, mpdev.ErrPrivacyWriteDenied
	}
	f.lastPrivacy = items
	return &wxopen.PrivacySetting{}, nil
}

func (f *fakeMPDev) Drafts(context.Context) ([]wxopen.TemplateDraft, error) { return f.drafts, nil }

func (f *fakeMPDev) Templates(context.Context, int) ([]wxopen.Template, error) {
	return f.templates, nil
}

func (f *fakeMPDev) AddTemplate(ctx context.Context, draftID int64, _ int) error {
	f.lastAddDraft = draftID
	f.addCalls++
	if f.onAdd != nil {
		return f.onAdd(ctx)
	}
	return f.addErr
}

func (f *fakeMPDev) DeleteTemplate(_ context.Context, templateID int64) error {
	f.lastDeleteID = templateID
	if f.afterDelete != nil && f.deleteErr == nil {
		f.afterDelete()
	}
	return f.deleteErr
}

// MPDev / PreAuthCode / Reconcile 与真实实现同构：未初始化时冒泡 ErrNotInitialized。
func (f *fakeRegistry) MPDev(context.Context) (adminapi.MPDevService, error) {
	if !f.initialized {
		return nil, bootstrap.ErrNotInitialized
	}
	if f.mpdev == nil {
		return &fakeMPDev{}, nil
	}
	return f.mpdev, nil
}

// Endpoints 与真实实现同构：**不收 ctx、不返回错误** ——
// 下推配置不依赖服务商凭据，没有「未初始化所以拿不到」这回事。
func (f *fakeRegistry) Endpoints() adminapi.EndpointService {
	if f.endpoints == nil {
		f.endpoints = &fakeEndpoints{}
	}
	return f.endpoints
}

func (f *fakeRegistry) Exchange(context.Context, string) (string, error) {
	return "", fmt.Errorf("unexpected authorization exchange")
}

func (f *fakeRegistry) PreAuthCode(context.Context) (string, error) {
	if !f.initialized {
		return "", bootstrap.ErrNotInitialized
	}
	if f.preAuthErr != nil {
		return "", f.preAuthErr
	}
	return "preauthcode-abc", nil
}

// 两个 ForceRefresh* 与真实实现同构：先过 Components（未初始化即冒泡
// ErrNotInitialized），成功只回过期时刻 —— 接口签名里根本没有令牌值。
func (f *fakeRegistry) ForceRefreshComponentToken(context.Context) (time.Time, error) {
	if !f.initialized {
		return time.Time{}, bootstrap.ErrNotInitialized
	}
	if f.tokens.err != nil {
		return time.Time{}, f.tokens.err
	}
	return testTokenExpiresAt, nil
}

func (f *fakeRegistry) ForceRefreshAuthorizerToken(_ context.Context, appID string) (time.Time, error) {
	f.tokens.lastAppID = appID
	if !f.initialized {
		return time.Time{}, bootstrap.ErrNotInitialized
	}
	if f.tokens.err != nil {
		return time.Time{}, f.tokens.err
	}
	return testTokenExpiresAt, nil
}

func (f *fakeRegistry) Reconcile(context.Context) (*reconcile.Report, error) {
	if !f.initialized {
		return nil, bootstrap.ErrNotInitialized
	}
	if f.reconcileErr != nil {
		return nil, f.reconcileErr
	}
	if f.report != nil {
		return f.report, nil
	}
	return &reconcile.Report{}, nil
}

func (*fakeMPDev) Categories(ctx context.Context, appID string) (*wxopen.CategoryList, error) {
	return &wxopen.CategoryList{}, nil
}

func (*fakeMPDev) CategoryOptions(ctx context.Context, appID string) ([]wxopen.CategoryOption, error) {
	return nil, nil
}

func (*fakeMPDev) AuditCategories(ctx context.Context, appID string) ([]wxopen.AuditCategory, error) {
	return nil, nil
}

func (*fakeMPDev) ChangeCategory(ctx context.Context, appID, action string, in wxopen.CategoryInput) error {
	return nil
}

func (*fakeMPDev) UploadCategoryFile(ctx context.Context, appID, name string, file io.Reader) (string, error) {
	return "temp", nil
}

func (*fakeMPDev) ComponentDomains(_ context.Context, _ string, _ mpdev.ComponentDomainChange) (*wxopen.ComponentDomains, error) {
	return &wxopen.ComponentDomains{Testing: []string{}}, nil
}
func (*fakeMPDev) DomainConfirmFile(context.Context) (*wxopen.DomainFile, error) {
	return &wxopen.DomainFile{FileName: "check.txt", FileContent: "secret"}, nil
}
func (*fakeMPDev) PublishComponentDomains(context.Context, mpdev.PublishInput) (*mpdev.PublishResult, error) {
	out := new(mpdev.PublishResult)
	out.Server.Status = "unknown"
	out.Business.Status = "not_run"
	return out, nil
}
