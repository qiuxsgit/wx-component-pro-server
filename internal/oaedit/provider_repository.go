package oaedit

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
)

const openAIProtocol = "openai-compatible"
const chatPath = "/chat/completions"

var (
	ErrProviderNotFound = errors.New("提供商不存在")
	ErrProviderInput    = errors.New("请填写提供商名称、API 基础地址和有效协议")
	ErrProviderName     = errors.New("此提供商名称已被使用")
	ErrProviderCatalog  = errors.New("获取模型列表失败，请检查提供商配置后重试")
)

type ProviderInput struct {
	Name               string  `json:"name"`
	BaseURL            string  `json:"base_url"`
	Protocol           string  `json:"protocol"`
	APIKey             string  `json:"api_key"`
	Platform           *string `json:"platform"`
	WebhookSecret      *string `json:"webhook_secret"`
	ClearWebhookSecret bool    `json:"clear_webhook_secret"`
}

type Provider struct {
	ID                      int64  `json:"id,string"`
	Name                    string `json:"name"`
	BaseURL                 string `json:"base_url"`
	Protocol                string `json:"protocol"`
	Platform                string `json:"platform"`
	KeyConfigured           bool   `json:"key_configured"`
	WebhookSecretConfigured bool   `json:"webhook_secret_configured"`
	References              int    `json:"references"`
}

type providerConnection struct {
	Provider
	key                   string
	legacyEndpoint        string
	webhookSecret         string
	previousWebhookSecret string
	previousUntil         sql.NullTime
}

type UpstreamModel struct {
	ID   string `json:"id"`
	Name string `json:"display_name"`
}

type sqlRowReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func validUpstreamModel(model string) bool {
	return model != "" && utf8.RuneCountInString(model) <= 128 && strings.IndexFunc(model, func(c rune) bool {
		return unicode.IsSpace(c) || unicode.IsControl(c)
	}) == -1
}

func readProvider(ctx context.Context, reader sqlRowReader, id int64) (providerConnection, error) {
	var p providerConnection
	var platform, webhookSecret, previousSecret sql.NullString
	err := reader.QueryRowContext(ctx, `SELECT p.id,p.name,p.base_url,p.protocol,p.key_enc,p.legacy_endpoint,p.key_enc<>'',
		COALESCE(p.platform,''),COALESCE(p.webhook_secret_enc,''),COALESCE(p.webhook_previous_secret_enc,''),p.webhook_previous_until,
		(SELECT COUNT(*) FROM oa_ai_agent a WHERE a.provider_id=p.id)+(SELECT COUNT(*) FROM oa_model_selection s
		JOIN oa_model m ON m.id=s.model_id WHERE s.id=? AND m.provider_id=p.id) FROM oa_ai_provider p WHERE p.id=?`, imageModelSlot, id).
		Scan(&p.ID, &p.Name, &p.BaseURL, &p.Protocol, &p.key, &p.legacyEndpoint, &p.KeyConfigured, &platform, &webhookSecret, &previousSecret, &p.previousUntil, &p.References)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrProviderNotFound
	}
	if err != nil {
		return p, err
	}
	p.Platform = platform.String
	p.webhookSecret = webhookSecret.String
	p.previousWebhookSecret = previousSecret.String
	p.WebhookSecretConfigured = p.webhookSecret != ""
	return p, nil
}

func (r *ModelRepository) Providers(ctx context.Context) ([]Provider, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT p.id,p.name,p.base_url,p.protocol,p.key_enc<>'',COALESCE(p.platform,''),COALESCE(p.webhook_secret_enc,'')<>'',
		(SELECT COUNT(*) FROM oa_ai_agent a WHERE a.provider_id=p.id)+(SELECT COUNT(*) FROM oa_model_selection s
		JOIN oa_model m ON m.id=s.model_id WHERE s.id=? AND m.provider_id=p.id) FROM oa_ai_provider p ORDER BY p.name,p.id`, imageModelSlot)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // Read-only cursor.
	list := []Provider{}
	for rows.Next() {
		var p Provider
		if err := rows.Scan(&p.ID, &p.Name, &p.BaseURL, &p.Protocol, &p.KeyConfigured, &p.Platform, &p.WebhookSecretConfigured, &p.References); err != nil {
			return nil, err
		}
		list = append(list, p)
	}
	return list, rows.Err()
}

func (r *ModelRepository) SaveProvider(ctx context.Context, id int64, in ProviderInput) (Provider, error) {
	p := Provider{ID: id, Name: strings.TrimSpace(in.Name), BaseURL: strings.TrimRight(strings.TrimSpace(in.BaseURL), "/"), Protocol: in.Protocol}
	if p.Name == "" || utf8.RuneCountInString(p.Name) > 80 || p.Protocol != openAIProtocol || p.BaseURL == "" || len(p.BaseURL) > 1024 {
		return p, ErrProviderInput
	}
	if in.WebhookSecret != nil && strings.TrimSpace(*in.WebhookSecret) != "" && in.ClearWebhookSecret {
		return p, ErrProviderInput
	}
	if in.Platform != nil && *in.Platform != "" && *in.Platform != "toapis" {
		return p, ErrProviderInput
	}
	old, err := readProvider(ctx, r.db, id)
	if id != 0 && err != nil {
		return p, err
	}
	if id != 0 && in.Platform == nil {
		p.Platform = old.Platform
	} else if in.Platform != nil {
		p.Platform = *in.Platform
	}
	if p.Platform != "toapis" && in.WebhookSecret != nil && strings.TrimSpace(*in.WebhookSecret) != "" {
		return p, ErrProviderInput
	}
	if id == 0 || p.BaseURL != strings.TrimRight(old.BaseURL, "/") {
		base, _, err := parseModelEndpoint(p.BaseURL, r.trustedEndpoint)
		if err != nil {
			return p, err
		}
		if strings.HasSuffix(base.Path, chatPath) {
			return p, ErrProviderInput
		}
		if err := validateModelEndpoint(ctx, p.BaseURL, r.trustedEndpoint); err != nil {
			return p, err
		}
	}
	var ciphertext string
	if key := strings.TrimSpace(in.APIKey); key != "" {
		ciphertext, err = r.sealKey(key)
		if err != nil {
			return p, err
		}
	}
	var webhookCiphertext string
	if in.WebhookSecret != nil && strings.TrimSpace(*in.WebhookSecret) != "" {
		webhookCiphertext, err = r.box.Seal(*in.WebhookSecret)
		if err != nil {
			return p, err
		}
	}
	err = r.aiWrite(ctx, func(tx *sql.Tx) error {
		if id == 0 {
			if ciphertext == "" {
				return ErrModelKeyRequired
			}
			return r.ids.Insert(ctx, "oa_ai_provider", func(id int64) error {
				p.ID = id
				_, err := tx.ExecContext(ctx, `INSERT INTO oa_ai_provider (id,name,base_url,protocol,key_enc,platform,webhook_secret_enc) VALUES (?,?,?,?,?,?,?)`,
					p.ID, p.Name, p.BaseURL, p.Protocol, ciphertext, p.Platform, webhookCiphertext)
				return err
			})
		}
		current, err := readProvider(ctx, tx, id)
		if err != nil {
			return err
		}
		if strings.TrimRight(old.BaseURL, "/") != strings.TrimRight(current.BaseURL, "/") {
			return ErrAgentChanged
		}
		legacy := current.legacyEndpoint
		if strings.TrimRight(current.BaseURL, "/") != p.BaseURL {
			if ciphertext == "" {
				return ErrModelKeyRequired
			}
			legacy = ""
		}
		if ciphertext == "" {
			ciphertext = current.key
		}
		var previousSecret string
		var previousUntil any
		switch {
		case p.Platform != "toapis" || in.ClearWebhookSecret:
			webhookCiphertext = ""
			previousSecret = ""
		case webhookCiphertext != "":
			previousSecret = current.webhookSecret
			if current.webhookSecret != "" {
				previousUntil = time.Now().Add(24 * time.Hour)
			}
		default:
			webhookCiphertext = current.webhookSecret
			previousSecret = current.previousWebhookSecret
			if current.previousUntil.Valid {
				previousUntil = current.previousUntil.Time
			}
		}
		p.References = current.References
		p.WebhookSecretConfigured = webhookCiphertext != ""
		_, err = tx.ExecContext(ctx, `UPDATE oa_ai_provider SET name=?,base_url=?,protocol=?,key_enc=?,legacy_endpoint=?,platform=?,webhook_secret_enc=?,webhook_previous_secret_enc=?,webhook_previous_until=? WHERE id=?`,
			p.Name, p.BaseURL, p.Protocol, ciphertext, legacy, p.Platform, webhookCiphertext, previousSecret, previousUntil, p.ID)
		return err
	})
	if database.IsDuplicateKey(err, "uk_oa_ai_provider_name") {
		err = ErrProviderName
	}
	p.KeyConfigured = ciphertext != ""
	if id == 0 {
		p.WebhookSecretConfigured = webhookCiphertext != ""
	}
	return p, err
}

func (r *ModelRepository) DeleteProvider(ctx context.Context, id int64) error {
	return r.aiWrite(ctx, func(tx *sql.Tx) error {
		p, err := readProvider(ctx, tx, id)
		if err != nil {
			return err
		}
		var billing bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM oa_model WHERE provider_id=?)`, id).Scan(&billing); err != nil {
			return err
		}
		if p.References > 0 || billing {
			return ErrAIReferenced
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM oa_ai_provider WHERE id=?`, id)
		return err
	})
}

func (r *ModelRepository) ProviderModels(ctx context.Context, id int64) ([]UpstreamModel, error) {
	p, err := readProvider(ctx, r.db, id)
	if err != nil {
		return nil, err
	}
	return r.providerModels(ctx, p)
}

func (r *ModelRepository) providerModel(p providerConnection, model string) (*Client, error) {
	endpoint := strings.TrimRight(p.BaseURL, "/") + chatPath
	if p.legacyEndpoint != "" {
		legacy, err := url.Parse(p.legacyEndpoint)
		if err != nil {
			return nil, ErrModelEndpoint
		}
		path := strings.TrimRight(legacy.Path, "/")
		// A migrated root or /v1 is an API base, not a full chat endpoint.
		if path != "" && path != "/v1" {
			endpoint = p.legacyEndpoint
		}
	}
	client, err := r.providerClient(endpoint)
	if err != nil {
		return nil, err
	}
	key, err := r.box.Open(p.key)
	if err != nil {
		return nil, err
	}
	return NewClient(endpoint, key, model, client), nil
}

func (r *ModelRepository) providerClient(endpoint string) (*http.Client, error) {
	_, trusted, err := parseModelEndpoint(endpoint, r.trustedEndpoint)
	if err != nil {
		return nil, err
	}
	if trusted {
		return http.DefaultClient, nil
	}
	return r.publicClient, nil
}

func (r *ModelRepository) providerModels(ctx context.Context, p providerConnection) ([]UpstreamModel, error) {
	endpoint, err := url.JoinPath(p.BaseURL, "models")
	if err != nil {
		return nil, ErrProviderCatalog
	}
	transport, err := r.providerClient(endpoint)
	if err != nil {
		return nil, err
	}
	key, err := r.box.Open(p.key)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, ErrProviderCatalog
	}
	req.Header.Set("Authorization", "Bearer "+key)
	client := *transport
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := client.Do(req)
	if err != nil {
		return nil, ErrProviderCatalog
	}
	defer res.Body.Close() //nolint:errcheck // Read-only response.
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, ErrProviderCatalog
	}
	return decodeProviderModels(res.Body)
}

func decodeProviderModels(reader io.Reader) ([]UpstreamModel, error) {
	const maxResponse = 2 << 20
	body, err := io.ReadAll(io.LimitReader(reader, maxResponse+1))
	var catalog struct {
		Data []struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			DisplayName string `json:"display_name"`
		} `json:"data"`
	}
	if err != nil || len(body) > maxResponse || json.Unmarshal(body, &catalog) != nil || catalog.Data == nil {
		return nil, ErrProviderCatalog
	}
	items := make([]UpstreamModel, 0, len(catalog.Data))
	seen := make(map[string]bool, len(catalog.Data))
	for _, item := range catalog.Data {
		if !validUpstreamModel(item.ID) || seen[item.ID] {
			continue
		}
		seen[item.ID] = true
		name := strings.TrimSpace(item.DisplayName)
		if name == "" {
			name = strings.TrimSpace(item.Name)
		}
		if name == "" {
			name = item.ID
		}
		items = append(items, UpstreamModel{ID: item.ID, Name: limitRunes(name, 160)})
	}
	return items, nil
}

func limitRunes(value string, limit int) string {
	for index := range value {
		if limit == 0 {
			return value[:index]
		}
		limit--
	}
	return value
}
