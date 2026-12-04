package systemconfig

import (
	"context"
	"fmt"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/config"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/secretbox"
)

// Store 是 Service 需要的持久化能力，便于测试替换。
//
// Create 与 Save 是两条刻意分开的写路径，语义差别见 Repository.Create 的注释：
// Create 是 insert-only 的「首次初始化」，Save 是覆盖写的「改凭据」。
type Store interface {
	Get(ctx context.Context) (*Row, error)
	Create(ctx context.Context, r *Row) error
	Save(ctx context.Context, r *Row) error
}

// Service 是加解密的唯一边界：出了这个类型，凭据要么是明文的
// config.ComponentConfig（内存里），要么是密文的 Row（库里）。
type Service struct {
	store Store
	box   *secretbox.Box
}

// NewService 构造服务。
func NewService(store Store, box *secretbox.Box) *Service {
	return &Service{store: store, box: box}
}

// Load 读取并解密服务商凭据，同时返回初始化时刻。
//
// 未初始化返回 ErrNotInitialized；解密失败返回包了 secretbox.ErrDecrypt 的错误
// —— 两者必须可区分：把「主密钥换了」误判成「未初始化」，会诱使运维重走 setup
// 覆盖掉本来好好的数据。
func (s *Service) Load(ctx context.Context) (config.ComponentConfig, time.Time, error) {
	row, err := s.store.Get(ctx)
	if err != nil {
		return config.ComponentConfig{}, time.Time{}, err
	}
	if row.InitializedAt == nil {
		return config.ComponentConfig{}, time.Time{}, ErrNotInitialized
	}

	secret, err := s.box.Open(row.AppSecretEnc)
	if err != nil {
		return config.ComponentConfig{}, time.Time{}, fmt.Errorf("systemconfig.Load 解密 app_secret: %w", err)
	}
	token, err := s.box.Open(row.TokenEnc)
	if err != nil {
		return config.ComponentConfig{}, time.Time{}, fmt.Errorf("systemconfig.Load 解密 token: %w", err)
	}
	aesKey, err := s.box.Open(row.EncodingAESKeyEnc)
	if err != nil {
		return config.ComponentConfig{}, time.Time{}, fmt.Errorf("systemconfig.Load 解密 encoding_aes_key: %w", err)
	}

	return config.ComponentConfig{
		AppID:          row.ComponentAppID,
		AppSecret:      secret,
		Token:          token,
		EncodingAESKey: aesKey,
	}, *row.InitializedAt, nil
}

// Init 是**首次初始化**的落库路径：加密、盖上初始化时刻，然后 insert-only 写入。
//
// [重要] 它与 Save 的分工是这个包的核心约定，不要合并（详见 Repository.Create）：
// 初始化时「谁先谁后」必须由数据库唯一键裁决，撞键直接返回 ErrAlreadyInitialized，
// 绝不转成 UPDATE 覆盖别人刚写进去的配置。setup.Complete 只该调这一个。
func (s *Service) Init(ctx context.Context, cred config.ComponentConfig) error {
	row, err := s.PrepareInit(cred)
	if err != nil {
		return err
	}
	if err := s.store.Create(ctx, row); err != nil {
		// 哨兵必须透传：setup 靠它把「别的实例抢先初始化了」转成 409/404，
		// 而不是当成一次写库故障回 500。
		return fmt.Errorf("systemconfig.Init: %w", err)
	}
	return nil
}

// PrepareInit 加密初始化配置，供初始化事务持久化。
func (s *Service) PrepareInit(cred config.ComponentConfig) (*Row, error) {
	return s.encrypt(cred)
}

// Save 加密并**覆盖**落库，同时刷新初始化时刻。
//
// [重要] 给将来的「改凭据」端点用（换 AppSecret、轮换 EncodingAESKey……）：
// 那种场景下「表里已经有一行」是前提而不是冲突，所以走先查后写、撞键回查转 UPDATE。
// **初始化不要调它**，调 Init —— 覆盖写在初始化场景下会让两次并发 Complete
// 交错成「库里存 B、某实例内存跑 A」且永不自愈。
func (s *Service) Save(ctx context.Context, cred config.ComponentConfig) error {
	row, err := s.encrypt(cred)
	if err != nil {
		return err
	}
	if err := s.store.Save(ctx, row); err != nil {
		return fmt.Errorf("systemconfig.Save: %w", err)
	}
	return nil
}

// encrypt 把明文凭据封成待落库的密文行，并盖上初始化时刻。
// 两条写路径（Init / Save）共用，保证「明文只在这一层短暂存在」这条边界只有一处。
func (s *Service) encrypt(cred config.ComponentConfig) (*Row, error) {
	secretEnc, err := s.box.Seal(cred.AppSecret)
	if err != nil {
		return nil, fmt.Errorf("systemconfig 加密 app_secret: %w", err)
	}
	tokenEnc, err := s.box.Seal(cred.Token)
	if err != nil {
		return nil, fmt.Errorf("systemconfig 加密 token: %w", err)
	}
	aesKeyEnc, err := s.box.Seal(cred.EncodingAESKey)
	if err != nil {
		return nil, fmt.Errorf("systemconfig 加密 encoding_aes_key: %w", err)
	}

	now := time.Now()
	return &Row{
		ComponentAppID:    cred.AppID,
		AppSecretEnc:      secretEnc,
		TokenEnc:          tokenEnc,
		EncodingAESKeyEnc: aesKeyEnc,
		InitializedAt:     &now,
	}, nil
}
