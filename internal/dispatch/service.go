package dispatch

import (
	"context"
	"fmt"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/secretbox"
)

// Store 是 Service 需要的持久化能力，便于测试替换。
type Store interface {
	GetForTenant(context.Context, string, int64) (*Row, error)
	Get(ctx context.Context, appID string) (*Row, error)
	Save(ctx context.Context, row *Row, allowPrivate bool) (bool, error)
	SaveSecret(ctx context.Context, appID, secretEnc string) error
	Delete(ctx context.Context, appID string) error
}

// Service 是本域**加解密的唯一边界**（与 systemconfig.Service 同构）：
// 出了这个类型，密钥要么是明文/掩码的 Endpoint（内存里），要么是密文的 Row（库里）。
//
// [重要] 这是全仓第二处持 *secretbox.Box 的地方，第一处是 systemconfig。
type Service struct {
	store      Store
	withTenant func(context.Context, int64, string, func(Store) error) error
	box        *secretbox.Box
}

// TenantStore serializes endpoint mutations with authorizer ownership changes.
type TenantStore interface {
	Store
	WithTenant(context.Context, int64, string, func(Store) error) error
}

// NewService 构造服务。
func NewService(store TenantStore, box *secretbox.Box) *Service {
	return &Service{store: store, box: box, withTenant: store.WithTenant}
}

// Get 读取配置，Secret 出**掩码**。未配置返回 ErrNoEndpoint。
//
// 这个方法喂的是管理端 GET，所以恒掩码 —— 明文只在生成的那一次响应里出，见 RotateSecret。
func (s *Service) Get(ctx context.Context, appID string) (*Endpoint, error) {
	return s.getMasked(s.store.Get(ctx, appID))
}

func (s *Service) GetForTenant(ctx context.Context, tid int64, appID string) (*Endpoint, error) {
	return s.getMasked(s.store.GetForTenant(ctx, appID, tid))
}

func (s *Service) getMasked(row *Row, err error) (*Endpoint, error) {
	if err != nil {
		return nil, err
	}
	return &Endpoint{
		AuthorizerAppID: row.AuthorizerAppID,
		URL:             row.URL,
		Secret:          MaskSecret(s.openOrMasked(row)),
		Enabled:         row.Enabled,
		PublicOnly:      row.PublicOnly,
		CreatedAt:       row.CreatedAt,
		UpdatedAt:       row.UpdatedAt,
	}, nil
}

// openOrMasked 解密密钥用于生成掩码；解不开时返回空串（掩码退化成全圆点）。
//
// 解不开主密钥就说明主密钥被换过，那是个要人介入的故障，但**不该让 GET 挂掉**：
// 管理员这时最需要看到的恰恰是「地址还在、密钥得重置」。真实错误由 Resolve 那条路
// 抛出去（转发是要用真值的），这里只影响一段展示文本。
func (s *Service) openOrMasked(row *Row) string {
	plain, err := s.box.Open(row.SecretEnc)
	if err != nil {
		return ""
	}
	return plain
}

// SaveResult 是一次 Save 的结果。
//
// Secret 只在**首次创建**时非空（明文，仅此一次）。后续更新一律为空 ——
// 调用方据此决定响应里要不要带 secret 字段，不必自己判断是不是新建。
type SaveResult struct {
	Endpoint *Endpoint
	Secret   string
	Created  bool
}

// Save 保存地址与启用状态；首次创建时顺带生成密钥并把明文带回来一次。
//
// [重要] 每次调用都先生成一个候选密钥，但只有真的走了 INSERT 分支它才落库
// （Repository.Save 的 UPDATE 分支不碰 secret_enc）。这样就不必先 Get 判存在性，
// 也就不存在「查到不存在 → 别人抢先插入 → 我返回了一个没落库的密钥」这个窗口。
// 白生成 32 字节随机数的代价可以忽略。
func (s *Service) Save(ctx context.Context, appID, rawURL string, enabled bool) (*SaveResult, error) {
	return s.save(ctx, appID, rawURL, enabled, preservePolicy)
}

// SavePublic keeps the tenant network boundary on both new and existing destinations.
func (s *Service) SavePublic(ctx context.Context, appID, rawURL string, enabled bool) (*SaveResult, error) {
	return s.save(ctx, appID, rawURL, enabled, requirePublic)
}

// SaveAllowPrivate explicitly removes a tenant network restriction on a platform edit.
func (s *Service) SaveAllowPrivate(ctx context.Context, appID, rawURL string, enabled bool) (*SaveResult, error) {
	return s.save(ctx, appID, rawURL, enabled, allowPrivate)
}

type destinationPolicy int

const (
	preservePolicy destinationPolicy = iota
	requirePublic
	allowPrivate
)

func (s *Service) save(ctx context.Context, appID, rawURL string, enabled bool, policy destinationPolicy) (*SaveResult, error) {
	if err := validateURL(rawURL, policy == requirePublic); err != nil {
		return nil, err
	}

	secret, err := GenerateSecret()
	if err != nil {
		return nil, err
	}
	secretEnc, err := s.box.Seal(secret)
	if err != nil {
		return nil, fmt.Errorf("dispatch.Save 加密密钥: %w", err)
	}

	row := &Row{AuthorizerAppID: appID, URL: rawURL, SecretEnc: secretEnc, Enabled: enabled, PublicOnly: policy == requirePublic}
	created, err := s.store.Save(ctx, row, policy == allowPrivate)
	if err != nil {
		return nil, err
	}

	if !created {
		// An update keeps the existing secret and may keep the stored public-only policy.
		// Read both from the same persisted endpoint snapshot.
		ep, err := s.Get(ctx, appID)
		if err != nil {
			return nil, err
		}
		return &SaveResult{Endpoint: ep}, nil
	}
	return &SaveResult{
		Created: true,
		Secret:  secret,
		Endpoint: &Endpoint{
			AuthorizerAppID: row.AuthorizerAppID,
			URL:             row.URL,
			Secret:          MaskSecret(secret),
			Enabled:         row.Enabled,
			PublicOnly:      row.PublicOnly,
			CreatedAt:       row.CreatedAt,
			UpdatedAt:       row.UpdatedAt,
		},
	}, nil
}

// RotateSecret 重置密钥，**明文返回一次**。未配置返回 ErrNoEndpoint。
//
// [重要] 这里的明文返回与那条铁律不冲突，边界必须写死，否则将来必被当成漏洞改掉：
//
// 铁律「任何端点都不返回 token，也不返回服务商三项密钥 —— 连掩码都不返回」针对的是
// **微信凭据**：它们由微信签发、本服务只是持有者、且有独立的获取途径。
//
// authorizer_endpoint.secret 相反 —— 它由**本服务生成、签发给下游**，
// 一次性展示是它唯一的分发方式。不给看等于这个功能没法用。
//
// 边界仍然收死：**只在生成的那一次响应里出明文**（本方法与 Save 的 Created 分支），
// 任何 Get 都只出掩码，且永不进日志。
func (s *Service) RotateSecret(ctx context.Context, appID string) (string, error) {
	secret, err := GenerateSecret()
	if err != nil {
		return "", err
	}
	secretEnc, err := s.box.Seal(secret)
	if err != nil {
		return "", fmt.Errorf("dispatch.RotateSecret 加密密钥: %w", err)
	}
	if err := s.store.SaveSecret(ctx, appID, secretEnc); err != nil {
		return "", err
	}
	return secret, nil
}

// Delete 删除配置。这是**删**不是停用 —— 停用改 enabled，删会连带删掉密钥，
// 下游得重新配一遍。
func (s *Service) Delete(ctx context.Context, appID string) error {
	return s.store.Delete(ctx, appID)
}

// Resolve 取**明文**密钥的配置，只给 Forwarder 用。
//
// 未配置返回 ErrNoEndpoint，已停用返回 ErrDisabled —— 两者管线都当「跳过」处理，
// 但 process_error 写的理由不同，排障时能看出是漏配了还是有人临时关了。
//
// **刻意不缓存**：每条回调一次单行查询 + 一次 AES-GCM 解密不到 1ms，而缓存会带来
// 「管理端改了地址不生效」这种最难查的运维问题。授权方数量是几十的量级。
func (s *Service) Resolve(ctx context.Context, appID string) (*Endpoint, error) {
	return s.ResolveDelivery(ctx, appID, nil)
}

func (s *Service) ResolveDelivery(ctx context.Context, appID string, tenantID *int64) (*Endpoint, error) {
	var row *Row
	var err error
	if tenantID == nil {
		row, err = s.store.Get(ctx, appID)
	} else {
		row, err = s.store.GetForTenant(ctx, appID, *tenantID)
	}
	if err != nil {
		return nil, err
	}
	if !row.Enabled {
		return nil, ErrDisabled
	}
	secret, err := s.box.Open(row.SecretEnc)
	if err != nil {
		// 这条**必须**是真错误而不是降级：拿不到密钥就签不出 X-Wxc-Signature，
		// 下游会把请求当成伪造的丢掉。当成故障往上抛，让微信重推、让流水标失败。
		return nil, fmt.Errorf("dispatch.Resolve(%s) 解密密钥: %w", appID, err)
	}
	return &Endpoint{
		AuthorizerAppID: row.AuthorizerAppID,
		URL:             row.URL,
		Secret:          secret,
		Enabled:         row.Enabled,
		PublicOnly:      row.PublicOnly,
		CreatedAt:       row.CreatedAt,
		UpdatedAt:       row.UpdatedAt,
	}, nil
}

func tenantEndpoint[T any](ctx context.Context, s *Service, tid int64, appID string, op func(*Service) (T, error)) (T, error) {
	var result T
	err := s.withTenant(ctx, tid, appID, func(rows Store) error {
		var err error
		result, err = op(&Service{store: rows, box: s.box})
		return err
	})
	if err != nil {
		var zero T
		return zero, err
	}
	return result, nil
}

func (s *Service) SaveForTenant(ctx context.Context, tid int64, appID, rawURL string, enabled bool) (*SaveResult, error) {
	return tenantEndpoint(ctx, s, tid, appID, func(scoped *Service) (*SaveResult, error) { return scoped.SavePublic(ctx, appID, rawURL, enabled) })
}

func (s *Service) RotateForTenant(ctx context.Context, tid int64, appID string) (string, error) {
	return tenantEndpoint(ctx, s, tid, appID, func(scoped *Service) (string, error) { return scoped.RotateSecret(ctx, appID) })
}

func (s *Service) DeleteForTenant(ctx context.Context, tid int64, appID string) error {
	return s.withTenant(ctx, tid, appID, func(rows Store) error { return rows.Delete(ctx, appID) })
}
