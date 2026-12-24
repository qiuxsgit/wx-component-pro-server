package authflow_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authflow"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

// errAt 返回第 n 次调用（0 基）应返回的错误；序列耗尽后返回 nil，
// 用来精确模拟「第一次 40001、第二次成功」这种按调用序变化的场景。
func errAt(seq []error, n int) error {
	if n < len(seq) {
		return seq[n]
	}
	return nil
}

type fakeWx struct {
	preAuthCode  string
	authResult   *wxopen.AuthResult
	info         *wxopen.AuthorizerInfo
	err          error
	queryAuthErr error
	getInfoErr   error
	gotAuthCode  string

	// 按调用序注入的错误，优先于上面的固定错误。
	preAuthErrSeq []error
	queryErrSeq   []error
	getInfoErrSeq []error

	// 每次调用收到的 componentToken——自愈重试必须用**新**令牌，不能拿旧的再打一次。
	preAuthTokens []string
	queryTokens   []string
	getInfoTokens []string
}

func (f *fakeWx) CreatePreAuthCode(_ context.Context, compToken, _ string) (string, int, error) {
	f.preAuthTokens = append(f.preAuthTokens, compToken)
	if err := errAt(f.preAuthErrSeq, len(f.preAuthTokens)-1); err != nil {
		return "", 0, err
	}
	return f.preAuthCode, 600, f.err
}

func (f *fakeWx) QueryAuth(_ context.Context, compToken, _, authCode string) (*wxopen.AuthResult, error) {
	f.queryTokens = append(f.queryTokens, compToken)
	f.gotAuthCode = authCode
	if err := errAt(f.queryErrSeq, len(f.queryTokens)-1); err != nil {
		return nil, err
	}
	if f.queryAuthErr != nil {
		return nil, f.queryAuthErr
	}
	if f.err != nil {
		return nil, f.err
	}
	return f.authResult, nil
}

func (f *fakeWx) GetAuthorizerInfo(_ context.Context, compToken, _, _ string) (*wxopen.AuthorizerInfo, error) {
	f.getInfoTokens = append(f.getInfoTokens, compToken)
	if err := errAt(f.getInfoErrSeq, len(f.getInfoTokens)-1); err != nil {
		return nil, err
	}
	if f.getInfoErr != nil {
		return nil, f.getInfoErr
	}
	if f.err != nil {
		return nil, f.err
	}
	return f.info, nil
}

// fakeCompToken 记录 Token/Invalidate 的调用次数：40001 自愈的关键不只是"最后成功了"，
// 而是"确实作废了缓存再重取"——只断言结果的用例守不住这一点。
type fakeCompToken struct {
	tok             string
	tokens          []string // 依次返回；耗尽后返回最后一个
	err             error
	invalidateErr   error
	tokenCalls      int
	invalidateCalls int
}

func (f *fakeCompToken) Token(context.Context) (string, error) {
	f.tokenCalls++
	if f.err != nil {
		return "", f.err
	}
	if len(f.tokens) == 0 {
		return f.tok, nil
	}
	i := min(f.tokenCalls-1, len(f.tokens)-1)
	return f.tokens[i], nil
}

func (f *fakeCompToken) Invalidate(context.Context) error {
	f.invalidateCalls++
	return f.invalidateErr
}

// recordingStore 记录写入顺序——落库顺序是本任务的硬要求。
type recordingStore struct {
	order          []string
	refreshToken   string
	accessToken    string
	profile        *authorizer.Profile
	statusCalls    []statusCall
	saveRTErr      error
	saveATErr      error
	saveProfileErr error
	setStatusErr   error
	// getProfile 是 GetProfile 的返回值；为 nil 时按 ErrNotFound 处理。
	// RefreshProfile 靠它判断本地状态要不要纠正。
	getProfile    *authorizer.Profile
	getProfileErr error
}

func (s *recordingStore) GetProfile(_ context.Context, appID string) (*authorizer.Profile, error) {
	s.order = append(s.order, "get")
	if s.getProfileErr != nil {
		return nil, s.getProfileErr
	}
	if s.getProfile != nil {
		return s.getProfile, nil
	}
	// 默认按"SaveProfile 刚新建了行"的真实行为返回：新建那条路径把状态置成已授权。
	return &authorizer.Profile{AppID: appID, AuthStatus: authorizer.AuthStatusAuthorized}, nil
}

type statusCall struct {
	appID  string
	status int8
	at     time.Time
}

func (s *recordingStore) SaveProfile(_ context.Context, p *authorizer.Profile) error {
	s.order = append(s.order, "profile")
	s.profile = p
	return s.saveProfileErr
}

func (s *recordingStore) SaveRefreshToken(_ context.Context, _, rt string) error {
	s.order = append(s.order, "refresh")
	s.refreshToken = rt
	return s.saveRTErr
}

func (s *recordingStore) SaveAccessToken(_ context.Context, _, at string, _ time.Time) error {
	s.order = append(s.order, "access")
	s.accessToken = at
	return s.saveATErr
}

func (s *recordingStore) SetAuthStatus(_ context.Context, appID string, status int8, at time.Time) error {
	s.order = append(s.order, "status")
	s.statusCalls = append(s.statusCalls, statusCall{appID: appID, status: status, at: at})
	return s.setStatusErr
}

func newService(wx authflow.WxClient, store authflow.AuthorizerStore) *authflow.Service {
	return newServiceWith(wx, &fakeCompToken{tok: "ctok"}, store)
}

func newServiceWith(wx authflow.WxClient, comp authflow.ComponentTokenProvider, store authflow.AuthorizerStore) *authflow.Service {
	return authflow.NewService(wx, comp, store, "wxcomp",
		slog.New(slog.NewTextHandler(io.Discard, nil)), cache.NewLocal())
}

// contains 报告 order 里是否出现过某个写入操作。
func contains(order []string, op string) bool {
	for _, got := range order {
		if got == op {
			return true
		}
	}
	return false
}

// refresh_token 不可再生，必须最先落库：中途失败时宁可账号信息缺失（下次可补），
// 也不能丢它。这个断言就是守这条顺序的。
func TestCompleteAuthorizationPersistsRefreshTokenFirst(t *testing.T) {
	wx := &fakeWx{
		authResult: &wxopen.AuthResult{
			AuthorizerAppID: "wxauth", AccessToken: "atok", RefreshToken: "rtok",
			ExpiresIn: 7200, FuncIDs: []int{1, 15},
		},
		info: &wxopen.AuthorizerInfo{NickName: "测试号", AccountType: 2, Raw: []byte(`{"a":1}`)},
	}
	store := &recordingStore{}
	svc := newService(wx, store)

	appID, err := svc.CompleteAuthorization(context.Background(), "authcode")
	if err != nil {
		t.Fatalf("CompleteAuthorization() error = %v", err)
	}
	if appID != "wxauth" {
		t.Fatalf("appID = %q, want wxauth", appID)
	}
	if len(store.order) == 0 || store.order[0] != "refresh" {
		t.Fatalf("落库顺序 = %v, want refresh 在最前", store.order)
	}
	if store.refreshToken != "rtok" {
		t.Fatalf("refreshToken = %q", store.refreshToken)
	}
	if store.accessToken != "atok" {
		t.Fatalf("accessToken = %q, want atok", store.accessToken)
	}
	if store.profile == nil || store.profile.NickName != "测试号" {
		t.Fatalf("profile = %+v", store.profile)
	}
	if len(store.profile.FuncIDs) != 2 {
		t.Fatalf("FuncIDs = %v, want 2 项", store.profile.FuncIDs)
	}
	if wx.gotAuthCode != "authcode" {
		t.Fatalf("送给微信的 auth_code = %q", wx.gotAuthCode)
	}
}

// refresh_token 落库失败必须整体失败——不能继续写账号信息制造"有账号无凭据"的半残记录。
func TestCompleteAuthorizationAbortsWhenRefreshTokenSaveFails(t *testing.T) {
	wantErr := errors.New("db down")
	wx := &fakeWx{
		authResult: &wxopen.AuthResult{AuthorizerAppID: "wxauth", RefreshToken: "rtok"},
		info:       &wxopen.AuthorizerInfo{},
	}
	store := &recordingStore{saveRTErr: wantErr}
	svc := newService(wx, store)

	if _, err := svc.CompleteAuthorization(context.Background(), "authcode"); !errors.Is(err, wantErr) {
		t.Fatalf("error = %v, want wrap %v", err, wantErr)
	}
	for _, op := range store.order {
		if op == "profile" || op == "access" {
			t.Fatalf("refresh 落库失败后不应继续写入, order = %v", store.order)
		}
	}
}

// 微信没返回 refresh_token 时必须报错——这是本流程的全部意义所在。
func TestCompleteAuthorizationRequiresRefreshToken(t *testing.T) {
	wx := &fakeWx{
		authResult: &wxopen.AuthResult{AuthorizerAppID: "wxauth", RefreshToken: ""},
		info:       &wxopen.AuthorizerInfo{},
	}
	store := &recordingStore{}
	svc := newService(wx, store)

	if _, err := svc.CompleteAuthorization(context.Background(), "authcode"); err == nil {
		t.Fatal("error = nil，微信未返回 refresh_token 时必须报错")
	}
	if len(store.order) != 0 {
		t.Fatalf("不应有任何写入, order = %v", store.order)
	}
}

// SaveAccessToken 失败时，仍返回成功。凭据已经安全落地了，access_token 下次刷新会补。
func TestCompleteAuthorizationDegradedWhenSaveAccessTokenFails(t *testing.T) {
	saveATErr := errors.New("db connection error")
	wx := &fakeWx{
		authResult: &wxopen.AuthResult{
			AuthorizerAppID: "wxauth", AccessToken: "atok", RefreshToken: "rtok",
			ExpiresIn: 7200, FuncIDs: []int{1},
		},
		info: &wxopen.AuthorizerInfo{NickName: "测试号", AccountType: 2, Raw: []byte(`{}`)},
	}
	store := &recordingStore{saveATErr: saveATErr}
	svc := newService(wx, store)

	appID, err := svc.CompleteAuthorization(context.Background(), "authcode")
	if err != nil {
		t.Fatalf("CompleteAuthorization() error = %v, want nil", err)
	}
	if appID != "wxauth" {
		t.Fatalf("appID = %q, want wxauth", appID)
	}
	if store.refreshToken != "rtok" {
		t.Fatalf("refreshToken should still be saved: %q", store.refreshToken)
	}
	// [重要] 只断言"没报错"守不住这条降级：把 Warn 之后改成提前 return 也照样绿，
	// 而账号信息会静默不再落库。必须断言降级后**仍然走到了 profile**。
	if !contains(store.order, "profile") {
		t.Fatalf("落库顺序 = %v，access_token 落库失败只应降级、不应中断后续账号信息落库", store.order)
	}
	if store.profile == nil {
		t.Fatal("profile 未落库：access_token 失败只是降级，不该连账号信息一起丢掉")
	}
}

// GetAuthorizerInfo 失败时，仍返回成功且不写入 profile。凭据已落库，账号信息下次可补。
func TestCompleteAuthorizationDegradedWhenGetAuthorizerInfoFails(t *testing.T) {
	getInfoErr := errors.New("wechat api error")
	wx := &fakeWx{
		authResult: &wxopen.AuthResult{
			AuthorizerAppID: "wxauth", AccessToken: "atok", RefreshToken: "rtok",
			ExpiresIn: 7200, FuncIDs: []int{1},
		},
		getInfoErr: getInfoErr,
	}
	store := &recordingStore{}
	svc := newService(wx, store)

	appID, err := svc.CompleteAuthorization(context.Background(), "authcode")
	if err != nil {
		t.Fatalf("CompleteAuthorization() error = %v, want nil", err)
	}
	if appID != "wxauth" {
		t.Fatalf("appID = %q, want wxauth", appID)
	}
	if store.refreshToken != "rtok" {
		t.Fatalf("refreshToken should be saved: %q", store.refreshToken)
	}
	if store.profile != nil {
		t.Fatalf("profile should not be saved when GetAuthorizerInfo fails, got %+v", store.profile)
	}
}

// SaveProfile 失败时，仍返回成功。凭据已经安全落地了，账号信息下次可补。
func TestCompleteAuthorizationDegradedWhenSaveProfileFails(t *testing.T) {
	saveProfileErr := errors.New("db write error")
	wx := &fakeWx{
		authResult: &wxopen.AuthResult{
			AuthorizerAppID: "wxauth", AccessToken: "atok", RefreshToken: "rtok",
			ExpiresIn: 7200, FuncIDs: []int{1},
		},
		info: &wxopen.AuthorizerInfo{NickName: "测试号", AccountType: 2, Raw: []byte(`{}`)},
	}
	store := &recordingStore{saveProfileErr: saveProfileErr}
	svc := newService(wx, store)

	appID, err := svc.CompleteAuthorization(context.Background(), "authcode")
	if err != nil {
		t.Fatalf("CompleteAuthorization() error = %v, want nil", err)
	}
	if appID != "wxauth" {
		t.Fatalf("appID = %q, want wxauth", appID)
	}
	if store.refreshToken != "rtok" {
		t.Fatalf("refreshToken should be saved: %q", store.refreshToken)
	}
}

// ---------------------------------------------------------------------------
// I1：重新授权后必须把 auth_status 置回"已授权"
// ---------------------------------------------------------------------------

// SaveProfile 命中已有行时走 update 分支、刻意不碰状态列（窄方法原则），
// 所以状态只能由 CompleteAuthorization 显式补上。没有这一步，
// 「授权 → 取消 → 重新授权」之后 auth_status 会永远停在 0。
func TestCompleteAuthorizationSetsAuthorizedStatus(t *testing.T) {
	wx := &fakeWx{
		authResult: &wxopen.AuthResult{
			AuthorizerAppID: "wxauth", AccessToken: "atok", RefreshToken: "rtok",
			ExpiresIn: 7200, FuncIDs: []int{1},
		},
		info: &wxopen.AuthorizerInfo{NickName: "测试号"},
	}
	store := &recordingStore{}
	svc := newService(wx, store)

	before := time.Now()
	if _, err := svc.CompleteAuthorization(context.Background(), "authcode"); err != nil {
		t.Fatalf("CompleteAuthorization() error = %v", err)
	}

	if len(store.statusCalls) != 1 {
		t.Fatalf("SetAuthStatus 调用 %d 次, want 1（落库顺序 = %v）", len(store.statusCalls), store.order)
	}
	got := store.statusCalls[0]
	if got.appID != "wxauth" {
		t.Fatalf("SetAuthStatus appid = %q, want wxauth", got.appID)
	}
	if got.status != authorizer.AuthStatusAuthorized {
		t.Fatalf("SetAuthStatus status = %d, want %d（已授权）", got.status, authorizer.AuthStatusAuthorized)
	}
	if got.at.Before(before) {
		t.Fatalf("SetAuthStatus 时间 = %v, want 不早于本次调用开始时刻 %v", got.at, before)
	}
	// 状态必须在账号信息之后落——先有行才谈得上改行上的状态。
	if len(store.order) < 2 || store.order[len(store.order)-1] != "status" ||
		store.order[len(store.order)-2] != "profile" {
		t.Fatalf("落库顺序 = %v, want ... profile, status", store.order)
	}
}

// 置状态失败按既有降级约定只 Warn 不中断：凭据与账号信息已落库，状态可后补。
func TestCompleteAuthorizationDegradedWhenSetAuthStatusFails(t *testing.T) {
	wx := &fakeWx{
		authResult: &wxopen.AuthResult{AuthorizerAppID: "wxauth", RefreshToken: "rtok"},
		info:       &wxopen.AuthorizerInfo{NickName: "测试号"},
	}
	store := &recordingStore{setStatusErr: errors.New("db down")}
	svc := newService(wx, store)

	appID, err := svc.CompleteAuthorization(context.Background(), "authcode")
	if err != nil {
		t.Fatalf("CompleteAuthorization() error = %v, want nil（置状态失败只降级）", err)
	}
	if appID != "wxauth" {
		t.Fatalf("appID = %q, want wxauth", appID)
	}
}

// ---------------------------------------------------------------------------
// I3：component_access_token 失效（40001）的一次性自愈重试
// ---------------------------------------------------------------------------

func tokenInvalidErr() error {
	return &wxopen.APIError{ErrCode: wxopen.ErrCodeInvalidCredential, ErrMsg: "invalid credential"}
}

// authorized 事件路径上 40001 不可逆：微信不重推、幂等键也会拦掉重推，
// 这次授权的 refresh_token 就永久拿不到。必须作废缓存、重取令牌、重试一次。
func TestCompleteAuthorizationSelfHealsOnceOnTokenInvalid(t *testing.T) {
	wx := &fakeWx{
		queryErrSeq: []error{tokenInvalidErr()}, // 第一次 40001，第二次放行
		authResult: &wxopen.AuthResult{
			AuthorizerAppID: "wxauth", RefreshToken: "rtok", FuncIDs: []int{1},
		},
		info: &wxopen.AuthorizerInfo{NickName: "测试号"},
	}
	comp := &fakeCompToken{tokens: []string{"stale", "fresh"}}
	store := &recordingStore{}
	svc := newServiceWith(wx, comp, store)

	appID, err := svc.CompleteAuthorization(context.Background(), "authcode")
	if err != nil {
		t.Fatalf("CompleteAuthorization() error = %v, want nil（40001 应自愈重试成功）", err)
	}
	if appID != "wxauth" {
		t.Fatalf("appID = %q, want wxauth", appID)
	}
	// 只断言"最后成功了"守不住自愈：必须证明 Invalidate 真的被调用过。
	if comp.invalidateCalls != 1 {
		t.Fatalf("Invalidate 调用 %d 次, want 1（不作废缓存就会拿同一个死 token 再打一次）", comp.invalidateCalls)
	}
	if len(wx.queryTokens) != 2 {
		t.Fatalf("QueryAuth 调用 %d 次, want 2", len(wx.queryTokens))
	}
	if wx.queryTokens[0] != "stale" || wx.queryTokens[1] != "fresh" {
		t.Fatalf("送出的令牌序列 = %v, want [stale fresh]（重试必须用重取的新令牌）", wx.queryTokens)
	}
	if store.refreshToken != "rtok" {
		t.Fatalf("refreshToken = %q, want rtok（自愈的全部意义就是把它拿到手）", store.refreshToken)
	}
}

// 持续 40001 不得无限重试：令牌类错误若一直出现，重试只会把微信接口打爆。
func TestCompleteAuthorizationRetriesOnlyOnceOnPersistentTokenInvalid(t *testing.T) {
	wx := &fakeWx{
		queryErrSeq: []error{tokenInvalidErr(), tokenInvalidErr(), tokenInvalidErr()},
		authResult:  &wxopen.AuthResult{AuthorizerAppID: "wxauth", RefreshToken: "rtok"},
		info:        &wxopen.AuthorizerInfo{},
	}
	comp := &fakeCompToken{tokens: []string{"a", "b", "c"}}
	store := &recordingStore{}
	svc := newServiceWith(wx, comp, store)

	if _, err := svc.CompleteAuthorization(context.Background(), "authcode"); err == nil {
		t.Fatal("error = nil, want 持续 40001 最终失败")
	}
	if len(wx.queryTokens) != 2 {
		t.Fatalf("QueryAuth 调用 %d 次, want 2（只重试一次，不得循环）", len(wx.queryTokens))
	}
	if comp.invalidateCalls != 1 {
		t.Fatalf("Invalidate 调用 %d 次, want 1", comp.invalidateCalls)
	}
	if len(store.order) != 0 {
		t.Fatalf("换不到授权信息时不该有任何写入, order = %v", store.order)
	}
}

// 非 token 类错误不得触发自愈：作废缓存会让全服务的令牌白白重取一次。
func TestCompleteAuthorizationDoesNotSelfHealOtherErrors(t *testing.T) {
	wx := &fakeWx{
		queryErrSeq: []error{&wxopen.APIError{ErrCode: 40013, ErrMsg: "invalid appid"}},
		authResult:  &wxopen.AuthResult{AuthorizerAppID: "wxauth", RefreshToken: "rtok"},
	}
	comp := &fakeCompToken{tok: "ctok"}
	svc := newServiceWith(wx, comp, &recordingStore{})

	if _, err := svc.CompleteAuthorization(context.Background(), "authcode"); err == nil {
		t.Fatal("error = nil, want 40013 冒泡")
	}
	if len(wx.queryTokens) != 1 {
		t.Fatalf("QueryAuth 调用 %d 次, want 1（非 token 错误不得重试）", len(wx.queryTokens))
	}
	if comp.invalidateCalls != 0 {
		t.Fatalf("Invalidate 调用 %d 次, want 0", comp.invalidateCalls)
	}
}

// 三处微信调用共用同一个自愈 helper，PreAuthCode 这一处也必须覆盖。
func TestPreAuthCodeSelfHealsOnceOnTokenInvalid(t *testing.T) {
	wx := &fakeWx{preAuthCode: "pac", preAuthErrSeq: []error{tokenInvalidErr()}}
	comp := &fakeCompToken{tokens: []string{"stale", "fresh"}}
	svc := newServiceWith(wx, comp, &recordingStore{})

	code, err := svc.PreAuthCode(context.Background())
	if err != nil {
		t.Fatalf("PreAuthCode() error = %v", err)
	}
	if code != "pac" {
		t.Fatalf("code = %q, want pac", code)
	}
	if comp.invalidateCalls != 1 {
		t.Fatalf("Invalidate 调用 %d 次, want 1", comp.invalidateCalls)
	}
	if len(wx.preAuthTokens) != 2 || wx.preAuthTokens[1] != "fresh" {
		t.Fatalf("送出的令牌序列 = %v, want [stale fresh]", wx.preAuthTokens)
	}
}

// GetAuthorizerInfo 这一处也走同一个 helper：40001 后重试一次即可拿到账号信息，
// 不必退化成"凭据落了、账号信息缺着"的降级态。
func TestGetAuthorizerInfoSelfHealsOnceOnTokenInvalid(t *testing.T) {
	wx := &fakeWx{
		authResult: &wxopen.AuthResult{
			AuthorizerAppID: "wxauth", RefreshToken: "rtok", FuncIDs: []int{1},
		},
		getInfoErrSeq: []error{tokenInvalidErr()},
		info:          &wxopen.AuthorizerInfo{NickName: "测试号"},
	}
	comp := &fakeCompToken{tokens: []string{"stale", "fresh"}}
	store := &recordingStore{}
	svc := newServiceWith(wx, comp, store)

	if _, err := svc.CompleteAuthorization(context.Background(), "authcode"); err != nil {
		t.Fatalf("CompleteAuthorization() error = %v", err)
	}
	if comp.invalidateCalls != 1 {
		t.Fatalf("Invalidate 调用 %d 次, want 1", comp.invalidateCalls)
	}
	if len(wx.getInfoTokens) != 2 {
		t.Fatalf("GetAuthorizerInfo 调用 %d 次, want 2", len(wx.getInfoTokens))
	}
	if store.profile == nil || store.profile.NickName != "测试号" {
		t.Fatalf("profile = %+v, want 自愈重试后账号信息已落库", store.profile)
	}
}

func TestSyncAuthorizedProfile(t *testing.T) {
	wx := &fakeWx{info: &wxopen.AuthorizerInfo{NickName: "新名称", HeadImg: "https://img/new", FuncIDs: []int{17}}}
	store := &recordingStore{getProfile: &authorizer.Profile{AppID: "wx", AuthStatus: authorizer.AuthStatusAuthorized}}
	svc := newService(wx, store)
	if err := svc.SyncAuthorizedProfile(context.Background(), "wx"); err != nil {
		t.Fatal(err)
	}
	p := store.profile
	if p == nil || p.AppID != "wx" || p.NickName != "新名称" || p.HeadImg != "https://img/new" || len(p.FuncIDs) != 1 || p.FuncIDs[0] != 17 {
		t.Fatalf("profile = %+v", p)
	}
	if len(store.statusCalls) != 0 || store.accessToken != "" || store.refreshToken != "" {
		t.Fatal("同步资料不应更改授权状态或令牌")
	}
}

func TestSyncAuthorizedProfileRejectsRevokedAccount(t *testing.T) {
	wx := &fakeWx{info: &wxopen.AuthorizerInfo{NickName: "新名称"}}
	store := &recordingStore{getProfile: &authorizer.Profile{AppID: "wx", AuthStatus: authorizer.AuthStatusUnauthorized}}
	err := newService(wx, store).SyncAuthorizedProfile(context.Background(), "wx")
	if !errors.Is(err, authorizer.ErrNeedReauth) || len(wx.getInfoTokens) != 0 || store.profile != nil || len(store.statusCalls) != 0 {
		t.Fatalf("revoked account: err=%v calls=%v", err, store.order)
	}
}

// RefreshProfile 是缺账号信息的授权方唯一的补齐路径：不需要 auth_code，只要 appid。
// 权限集与原文快照都必须落进去。
func TestRefreshProfileSavesFullInfo(t *testing.T) {
	wx := &fakeWx{info: &wxopen.AuthorizerInfo{
		NickName:      "测试小程序",
		HeadImg:       "http://img",
		UserName:      "gh_abc",
		Alias:         "myalias",
		PrincipalName: "某公司",
		ServiceType:   2,
		VerifyType:    0,
		AccountType:   2,
		FuncIDs:       []int{1, 15},
		Raw:           []byte(`{"nick_name":"测试小程序"}`),
	}}
	store := &recordingStore{}
	svc := newService(wx, store)

	if err := svc.RefreshProfile(context.Background(), "wxauth001"); err != nil {
		t.Fatalf("RefreshProfile() error = %v", err)
	}

	if store.profile == nil {
		t.Fatal("账号信息没落库")
	}
	if store.profile.AppID != "wxauth001" || store.profile.NickName != "测试小程序" {
		t.Errorf("profile = %+v", store.profile)
	}
	if store.profile.AccountType != 2 {
		t.Errorf("AccountType = %d, want 2", store.profile.AccountType)
	}
	if len(store.profile.FuncIDs) != 2 {
		t.Errorf("FuncIDs = %v, want [1 15]——权限集必须落库",
			store.profile.FuncIDs)
	}
	if len(store.profile.RawInfo) == 0 {
		t.Error("RawInfo 为空，原文快照丢了")
	}
}

// 本地状态已经是"已授权"时不得再写一次状态：SetAuthStatus 会刷新 authorized_at，
// 而那一列的含义是「最近一次授权成功时刻」，不是「最近一次对账时刻」。
func TestRefreshProfileLeavesAuthorizedStatusAlone(t *testing.T) {
	wx := &fakeWx{info: &wxopen.AuthorizerInfo{NickName: "n"}}
	store := &recordingStore{
		getProfile: &authorizer.Profile{AppID: "wxauth002", AuthStatus: authorizer.AuthStatusAuthorized},
	}
	svc := newService(wx, store)

	if err := svc.RefreshProfile(context.Background(), "wxauth002"); err != nil {
		t.Fatalf("RefreshProfile() error = %v", err)
	}
	if len(store.statusCalls) != 0 {
		t.Fatalf("写了 %d 次状态，want 0（会把 authorized_at 刷成对账时刻）", len(store.statusCalls))
	}
}

// 反过来：本地记着"已取消"而微信这条接口调得通，说明重新授权的事件丢了，必须纠正回来。
// 不纠正的话 /inner/authorizer 会对一个完全正常的授权方报「需重新授权」。
func TestRefreshProfileFixesStaleUnauthorizedStatus(t *testing.T) {
	wx := &fakeWx{info: &wxopen.AuthorizerInfo{NickName: "n"}}
	store := &recordingStore{
		getProfile: &authorizer.Profile{AppID: "wxauth003", AuthStatus: authorizer.AuthStatusUnauthorized},
	}
	svc := newService(wx, store)

	if err := svc.RefreshProfile(context.Background(), "wxauth003"); err != nil {
		t.Fatalf("RefreshProfile() error = %v", err)
	}
	if len(store.statusCalls) != 1 {
		t.Fatalf("写了 %d 次状态，want 1", len(store.statusCalls))
	}
	if store.statusCalls[0].status != authorizer.AuthStatusAuthorized {
		t.Errorf("status = %d, want 已授权", store.statusCalls[0].status)
	}
}

// 微信调用失败要返回错误而不是静默成功：调用方（对账）靠它逐条收集失败原因。
func TestRefreshProfileReturnsWechatError(t *testing.T) {
	wx := &fakeWx{getInfoErr: errors.New("40013 invalid appid")}
	store := &recordingStore{}
	svc := newService(wx, store)

	if err := svc.RefreshProfile(context.Background(), "wxauth004"); err == nil {
		t.Fatal("RefreshProfile() = nil, want error")
	}
	if store.profile != nil {
		t.Error("微信调用失败却写了账号信息")
	}
}

func (f *fakeWx) SendCustomText(context.Context, string, string, string) error {
	return errors.New("unexpected customer service message")
}
