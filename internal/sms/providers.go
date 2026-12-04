package sms

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/secretbox"
)

var ErrProviderConfig = errors.New("短信供应商列表不完整、重复或缺少启用所需的配置")

// ProviderConfig 是管理端提交和加密存储的值，仅 ProviderView 可返回给客户端。
type ProviderConfig struct {
	Provider        string `json:"provider"`
	Enabled         bool   `json:"enabled"`
	AccessKeyID     string `json:"access_key_id"`
	AccessKeySecret string `json:"access_key_secret"`
	SignName        string `json:"sign_name"`
	TemplateCode    string `json:"template_code"`
}

type ProviderView struct {
	Provider                  string `json:"provider"`
	Enabled                   bool   `json:"enabled"`
	AccessKeyIDConfigured     bool   `json:"access_key_id_configured"`
	AccessKeySecretConfigured bool   `json:"access_key_secret_configured"`
	SignName                  string `json:"sign_name"`
	TemplateCode              string `json:"template_code"`
}

func (p ProviderConfig) complete() bool {
	return p.AccessKeyID != "" && p.AccessKeySecret != "" && p.SignName != "" && p.TemplateCode != ""
}

func providerViews(configs []ProviderConfig) []ProviderView {
	views := make([]ProviderView, 0, len(configs))
	for _, p := range configs {
		views = append(views, ProviderView{
			Provider: p.Provider, Enabled: p.Enabled,
			AccessKeyIDConfigured: p.AccessKeyID != "", AccessKeySecretConfigured: p.AccessKeySecret != "",
			SignName: p.SignName, TemplateCode: p.TemplateCode,
		})
	}
	return views
}

type senderFactory func(ProviderConfig) (Sender, error)

var adapters = map[string]senderFactory{"aliyun": func(p ProviderConfig) (Sender, error) {
	return NewAliyun(p.AccessKeyID, p.AccessKeySecret, p.SignName, p.TemplateCode)
}}

func mergeProviders(old, input []ProviderConfig) ([]ProviderConfig, error) {
	if len(input) != len(adapters) {
		return nil, ErrProviderConfig
	}
	previous := map[string]ProviderConfig{}
	for _, p := range old {
		previous[p.Provider] = p
	}
	seen := map[string]bool{}
	configs := make([]ProviderConfig, 0, len(input))
	for _, p := range input {
		if adapters[p.Provider] == nil || seen[p.Provider] {
			return nil, ErrProviderConfig
		}
		seen[p.Provider] = true
		p.SignName = strings.TrimSpace(p.SignName)
		p.TemplateCode = strings.TrimSpace(p.TemplateCode)
		if p.AccessKeyID = strings.TrimSpace(p.AccessKeyID); p.AccessKeyID == "" {
			p.AccessKeyID = previous[p.Provider].AccessKeyID
		}
		if p.AccessKeySecret = strings.TrimSpace(p.AccessKeySecret); p.AccessKeySecret == "" {
			p.AccessKeySecret = previous[p.Provider].AccessKeySecret
		}
		if p.Enabled && !p.complete() {
			return nil, ErrProviderConfig
		}
		configs = append(configs, p)
	}
	return configs, nil
}

// ProviderStore 在单行平台设置中保存有序配置。
type ProviderStore struct {
	db  *sql.DB
	box *secretbox.Box
}

func NewProviderStore(db *sql.DB, box *secretbox.Box) *ProviderStore {
	return &ProviderStore{db: db, box: box}
}

const readProvidersSQL = "SELECT sms_providers_enc FROM platform_setting WHERE id = -1"

func (s *ProviderStore) decode(row *sql.Row) ([]ProviderConfig, error) {
	var cipher sql.NullString
	if err := row.Scan(&cipher); err != nil {
		return nil, err
	}
	var configs []ProviderConfig
	if cipher.Valid {
		plain, err := s.box.Open(cipher.String)
		if err != nil {
			return nil, err
		}
		if json.Unmarshal([]byte(plain), &configs) != nil {
			return nil, errors.New("sms: invalid stored provider configuration")
		}
	}
	for name := range adapters {
		found := false
		for _, p := range configs {
			if p.Provider == name {
				found = true
				break
			}
		}
		if !found {
			configs = append(configs, ProviderConfig{Provider: name})
		}
	}
	return configs, nil
}

func (s *ProviderStore) read(ctx context.Context) ([]ProviderConfig, error) {
	return s.decode(s.db.QueryRowContext(ctx, readProvidersSQL))
}

func (s *ProviderStore) List(ctx context.Context) ([]ProviderView, error) {
	configs, err := s.read(ctx)
	if err != nil {
		return nil, err
	}
	return providerViews(configs), nil
}

func (s *ProviderStore) Update(ctx context.Context, input []ProviderConfig) ([]ProviderView, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	old, err := s.decode(tx.QueryRowContext(ctx, readProvidersSQL+" FOR UPDATE"))
	if err != nil {
		return nil, err
	}
	configs, err := mergeProviders(old, input)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(configs)
	if err != nil {
		return nil, err
	}
	cipher, err := s.box.Seal(string(raw))
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE platform_setting SET sms_providers_enc = ?, updated_at = NOW() WHERE id = -1", cipher); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return providerViews(configs), nil
}

type rotation struct {
	read      func(context.Context) ([]ProviderConfig, error)
	factories map[string]senderFactory
	cache     cache.Cache
}

func (s *ProviderStore) Sender(mc cache.Cache) Sender {
	return &rotation{read: s.read, factories: adapters, cache: mc}
}

func (r *rotation) Send(ctx context.Context, phone, code string) error {
	configs, err := r.read(ctx)
	if err != nil {
		return err
	}
	enabled := make([]ProviderConfig, 0, len(configs))
	for _, p := range configs {
		if p.Enabled && p.complete() && r.factories[p.Provider] != nil {
			enabled = append(enabled, p)
		}
	}
	if len(enabled) == 0 {
		return ErrUnavailable
	}
	cursor, err := r.cache.Incr(ctx, "wxcp:sms:cursor:"+phone)
	if err != nil {
		return err
	}
	p := enabled[(cursor-1)%int64(len(enabled))]
	sender, err := r.factories[p.Provider](p)
	if err != nil {
		return err
	}
	return sender.Send(ctx, phone, code)
}
