package setup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/bootstrap"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/config"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/systemconfig"
)

// tokenCacheKey 是初始 token 摘要在缓存里的键。
//
// [重要] 放缓存而非进程内存，是为了多实例：只有抢到 SetNX 的那个实例生成并公布
// token，其它实例共用同一个摘要做校验。否则「日志里的 token 只能解锁某一个实例」。
const tokenCacheKey = "wxcp:setup:token"

// tokenTTL 给初始 token 一个上限。服务若长期未初始化，token 过期后重启会重新生成。
const tokenTTL = 30 * 24 * time.Hour

// 哨兵错误。
var (
	ErrAlreadyInitialized = errors.New("setup: 系统已初始化")
	ErrBadSetupToken      = errors.New("setup: 初始 token 不正确")
)

// Store persists the initial configuration and owner in a single transaction.
type Store interface {
	Initialize(ctx context.Context, username, hash string, row *systemconfig.Row, callbackOrigin string) error
}

// Deps 是 Service 的依赖。
type Deps struct {
	SysConfig *systemconfig.Service
	Store     Store
	Registry  *bootstrap.Registry
	MC        cache.Cache
	Logger    *slog.Logger
	// TokenFile 是初始 token 的落盘路径，来自 config.Security.SetupTokenFile。
	TokenFile string
}

// Service 承载初始化流程。
type Service struct{ d Deps }

// NewService 构造服务。
func NewService(d Deps) *Service { return &Service{d: d} }

// CompleteInput 是完成初始化所需的全部输入。
type CompleteInput struct {
	Username             string
	Password             string
	Cred                 config.ComponentConfig
	WeChatCallbackOrigin string
}

// Initialized 判断系统是否已完成初始化。
func (s *Service) Initialized(ctx context.Context) bool {
	if s.d.Registry.Initialized() {
		return true
	}
	_, err := s.d.Registry.Components(ctx)
	return err == nil
}

// Prepare 在进程启动时调用。
//
// 已初始化 → 装配组件后返回。未初始化 → 生成初始 token（多实例下只有一个实例
// 抢到生成权），WARN 打日志并落盘，然后返回 nil：服务照常监听端口，进入未初始化状态。
//
// 返回错误只在「已初始化但装配失败」时发生——比如主密钥换了解不开密文。
// 那种情况必须让进程启动失败，不能静默降级成未初始化，否则运维会以为要重走 setup，
// 一走就把好好的配置覆盖掉。
func (s *Service) Prepare(ctx context.Context) error {
	_, err := s.d.Registry.Components(ctx)
	switch {
	case err == nil:
		s.d.Logger.Info("setup: 系统已初始化，组件装配完成")
		return nil
	case !errors.Is(err, bootstrap.ErrNotInitialized):
		return fmt.Errorf("setup.Prepare 装配已初始化的系统失败（主密钥是否变更？）: %w", err)
	}

	return s.publishInitialToken(ctx)
}

// publishInitialToken 生成并公布初始 token；已有则跳过（别的实例先到了）。
func (s *Service) publishInitialToken(ctx context.Context) error {
	token, err := GenerateToken()
	if err != nil {
		return err
	}

	fresh, err := s.d.MC.SetNX(ctx, tokenCacheKey, HashToken(token), tokenTTL)
	if err != nil {
		return fmt.Errorf("setup.publishInitialToken 写缓存: %w", err)
	}
	if !fresh {
		s.d.Logger.Warn("setup: 系统未初始化，初始 token 已由其它实例生成，请查看该实例的日志或 token 文件")
		return nil
	}

	if err := WriteTokenFile(s.d.TokenFile, token); err != nil {
		// 落盘失败不阻断启动：日志里那份仍然能用。
		s.d.Logger.Error("setup: 初始 token 落盘失败，请从下面的日志行取用", "err", err, "path", s.d.TokenFile)
	}

	// [重要] 这是全项目唯一一处刻意把凭据打进日志的地方 —— 这就是它的交付方式。
	// 格式固定，便于 grep 'INITIAL SETUP TOKEN'。
	s.d.Logger.Warn("setup: 系统尚未初始化，请访问 /setup 完成初始化")
	s.d.Logger.Warn("INITIAL SETUP TOKEN: " + token)
	s.d.Logger.Warn("setup: 初始 token 也已写入文件", "path", s.d.TokenFile)
	return nil
}

// Unlock 校验初始 token。已初始化时一律拒绝。
func (s *Service) Unlock(ctx context.Context, token string) error {
	if s.Initialized(ctx) {
		return ErrAlreadyInitialized
	}

	digest, ok, err := s.d.MC.Get(ctx, tokenCacheKey)
	if err != nil {
		return fmt.Errorf("setup.Unlock 读缓存: %w", err)
	}
	if !ok || !TokenMatches(digest, token) {
		// 不打入参 token，只记事件本身：这是登录类失败，值不该进日志。
		s.d.Logger.Warn("setup: 初始 token 校验失败")
		return ErrBadSetupToken
	}
	return nil
}

// Complete 在验证凭据后原子写入服务商配置与所有者账号，提交后装配运行时组件。
func (s *Service) Complete(ctx context.Context, in CompleteInput) error {
	if s.Initialized(ctx) {
		return ErrAlreadyInitialized
	}

	hash, err := adminuser.HashPassword(in.Password)
	if err != nil {
		// ErrPasswordTooShort / ErrPasswordTooLong 要原样上抛，handler 靠它们分流成 400
		return err
	}

	// 只校验、不装配：凭据非法（比如 EncodingAESKey 长度不对）在这里就会失败，
	// 那时管理员还没建、system_config 还没写、Registry 也没被改动，可以重填。
	if err := s.d.Registry.Validate(in.Cred); err != nil {
		return fmt.Errorf("setup.Complete 凭据无法装配: %w", err)
	}

	row, err := s.d.SysConfig.PrepareInit(in.Cred)
	if err != nil {
		return err
	}
	if err := s.d.Store.Initialize(ctx, in.Username, hash, row, in.WeChatCallbackOrigin); err != nil {
		if errors.Is(err, systemconfig.ErrAlreadyInitialized) {
			return ErrAlreadyInitialized
		}
		return err
	}

	if _, err := s.d.Registry.Assemble(ctx, in.Cred); err != nil {
		return fmt.Errorf("setup.Complete 装配运行时组件: %w", err)
	}

	if err := s.d.MC.Del(ctx, tokenCacheKey); err != nil {
		s.d.Logger.Error("setup: 作废初始 token 失败", "err", err)
	}
	if err := RemoveTokenFile(s.d.TokenFile); err != nil {
		s.d.Logger.Error("setup: 删除初始 token 文件失败", "err", err, "path", s.d.TokenFile)
	}

	s.d.Logger.Info("setup: 初始化完成", "username", in.Username, "component_appid", in.Cred.AppID)
	return nil
}
