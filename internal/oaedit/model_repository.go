package oaedit

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/secretbox"
)

var (
	ErrModelNotFound    = errors.New("模型配置不存在")
	ErrModelKeyInvalid  = errors.New("API Key 格式不正确")
	ErrModelKeyRequired = errors.New("新增模型或更改接口地址时，请填写 API Key")
	ErrModelInput       = errors.New("请填写模型名称、模型 ID 和接口地址")
	ErrModelPrice       = errors.New("请输入有效的加价倍率，最多八位小数且最低为 1")
	ErrModelBilling     = errors.New("请填写正整数的输入和输出 Token 上限，并选择输出上限参数")
)

var modelDecimal = regexp.MustCompile(`^(0|[1-9][0-9]{0,9})(\.[0-9]{1,8})?$`)

func validModelDecimal(value string) bool { return modelDecimal.MatchString(value) }

type ModelSettingsInput struct {
	Name          string         `json:"name"`
	Endpoint      string         `json:"endpoint"`
	Model         string         `json:"model"`
	Markup        string         `json:"markup"`
	APIKey        string         `json:"api_key"`
	BillingLimits *BillingLimits `json:"billing_limits"`
}

type ModelSettings struct {
	ID            int64         `json:"id,string"`
	Name          string        `json:"name"`
	Endpoint      string        `json:"endpoint"`
	Model         string        `json:"model"`
	Markup        string        `json:"markup"`
	KeyConfigured bool          `json:"key_configured"`
	BillingLimits BillingLimits `json:"billing_limits"`
}

type BillingLimits struct {
	InputLimit  int64  `json:"input_limit"`
	OutputLimit int64  `json:"output_limit"`
	OutputField string `json:"output_field"`
}

func (l BillingLimits) Configured() bool {
	return l.InputLimit > 0 && l.OutputLimit > 0 && (l.OutputField == "max_tokens" || l.OutputField == "max_completion_tokens")
}

type AgentRole int64

// Each role uses a reserved ID in oa_model_selection. The previous singleton row belongs to the editor.
const OfficialEditor AgentRole = -1

type ModelListItem struct {
	ModelSettings
	// Read-only fields for the previous admin bundle during rolling deployment.
	InputCost  string `json:"input_cost"`
	OutputCost string `json:"output_cost"`
}

type ModelList struct {
	Items        []ModelListItem `json:"items"`
	ActiveID     *int64          `json:"active_id,string"`
	CurrentModel string          `json:"current_model"`
}

type ModelRepository struct {
	db              *sql.DB
	ids             *idgen.Generator
	box             *secretbox.Box
	trustedEndpoint string
	legacy          Model
	legacyName      string
	publicClient    *http.Client
}

func NewModelRepository(db *sql.DB, ids *idgen.Generator, box *secretbox.Box, trustedEndpoint string, legacy Model, legacyName string) *ModelRepository {
	return &ModelRepository{db: db, ids: ids, box: box, trustedEndpoint: trustedEndpoint, legacy: legacy, legacyName: legacyName, publicClient: newPublicModelClient()}
}

func (r *ModelRepository) List(ctx context.Context) (ModelList, error) {
	list := ModelList{Items: make([]ModelListItem, 0), CurrentModel: r.legacyName}
	rows, err := r.db.QueryContext(ctx, `SELECT m.id, m.name, m.endpoint, m.model, m.markup, m.input_cost, m.output_cost,
	    m.key_enc <> '', COALESCE(s.model_id = m.id, 0),
	    COALESCE(m.billing_input_limit,0),m.billing_output_limit,m.billing_output_field
		FROM oa_model m LEFT JOIN oa_model_selection s ON s.id=? ORDER BY m.name,m.id`, OfficialEditor)
	if err != nil {
		return list, err
	}
	defer rows.Close() //nolint:errcheck // Read-only query.
	for rows.Next() {
		var item ModelListItem
		var active bool
		if err := rows.Scan(&item.ID, &item.Name, &item.Endpoint, &item.Model, &item.Markup, &item.InputCost, &item.OutputCost, &item.KeyConfigured, &active,
			&item.BillingLimits.InputLimit, &item.BillingLimits.OutputLimit, &item.BillingLimits.OutputField); err != nil {
			return list, err
		}
		if active {
			list.ActiveID = &item.ID
			list.CurrentModel = item.Name
		}
		list.Items = append(list.Items, item)
	}
	return list, rows.Err()
}

func (r *ModelRepository) AgentBinding(ctx context.Context, role AgentRole) (*int64, string, error) {
	var id *int64
	var name sql.NullString
	err := r.db.QueryRowContext(ctx, `SELECT m.id,m.name FROM oa_model_selection s LEFT JOIN oa_model m ON m.id=s.model_id
		WHERE s.id=?`, role).Scan(&id, &name)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, "", err
	}
	if id == nil && role == OfficialEditor {
		return nil, r.legacyName, nil
	}
	return id, name.String, nil
}

type SelectedModel struct {
	ID            int64
	Name          string
	Markup        string
	Client        *Client
	BillingLimits BillingLimits
	AgentID       int64
	AgentName     string
	ProviderID    int64
	ProviderName  string
	UpstreamModel string
}

func (r *ModelRepository) Current(ctx context.Context) (Model, error) {
	return r.ModelForAgent(ctx, OfficialEditor)
}

func (r *ModelRepository) ModelForAgent(ctx context.Context, role AgentRole) (Model, error) {
	item, err := r.SelectionForAgent(ctx, role)
	if errors.Is(err, ErrModelNotFound) && role == OfficialEditor {
		return r.legacy, nil
	}
	if err != nil {
		return nil, err
	}
	return item.Client, nil
}

func (r *ModelRepository) SelectionForAgent(ctx context.Context, role AgentRole) (SelectedModel, error) {
	var item SelectedModel
	var endpoint, model, ciphertext string
	err := r.db.QueryRowContext(ctx, `SELECT m.id,m.name,m.markup,m.endpoint,m.model,m.key_enc,
		COALESCE(m.billing_input_limit,0),m.billing_output_limit,m.billing_output_field
		FROM oa_model_selection s JOIN oa_model m ON m.id=s.model_id WHERE s.id=?`, role).
		Scan(&item.ID, &item.Name, &item.Markup, &endpoint, &model, &ciphertext,
			&item.BillingLimits.InputLimit, &item.BillingLimits.OutputLimit, &item.BillingLimits.OutputField)
	if errors.Is(err, sql.ErrNoRows) {
		return item, ErrModelNotFound
	}
	if err != nil {
		return item, err
	}
	_, trusted, err := parseModelEndpoint(endpoint, r.trustedEndpoint)
	if err != nil {
		return item, err
	}
	key, err := r.box.Open(ciphertext)
	if err != nil {
		return item, err
	}
	client := r.publicClient
	if trusted {
		client = nil
	}
	item.Client = NewClient(endpoint, key, model, client)
	return item, nil
}

func validateModelSettings(item ModelSettings) error {
	if item.Name == "" || utf8.RuneCountInString(item.Name) > 40 ||
		item.Model == "" || utf8.RuneCountInString(item.Model) > 128 ||
		item.Endpoint == "" || len(item.Endpoint) > 1024 {
		return ErrModelInput
	}
	if !validModelDecimal(item.Markup) || strings.HasPrefix(item.Markup, "0") {
		return ErrModelPrice
	}
	return nil
}

func validateBillingLimits(limits *BillingLimits) error {
	if limits == nil || *limits == (BillingLimits{}) || limits.Configured() {
		return nil
	}
	return ErrModelBilling
}

func modelSettingsFromInput(in ModelSettingsInput) ModelSettings {
	return ModelSettings{
		Name: strings.TrimSpace(in.Name), Model: strings.TrimSpace(in.Model), Endpoint: strings.TrimSpace(in.Endpoint),
		Markup: strings.TrimSpace(in.Markup),
	}
}

func (r *ModelRepository) Create(ctx context.Context, input ModelSettingsInput) (ModelSettings, error) {
	item := modelSettingsFromInput(input)
	if err := validateModelSettings(item); err != nil {
		return item, err
	}
	if err := validateBillingLimits(input.BillingLimits); err != nil {
		return item, err
	}
	if input.BillingLimits != nil {
		item.BillingLimits = *input.BillingLimits
	}
	ciphertext, err := r.sealKey(input.APIKey)
	if err != nil {
		return item, err
	}
	if err := validateModelEndpoint(ctx, item.Endpoint, r.trustedEndpoint); err != nil {
		return item, err
	}
	err = r.ids.Insert(ctx, "oa_model", func(id int64) error {
		item.ID = id
		_, err := r.db.ExecContext(ctx, `INSERT INTO oa_model (id,name,endpoint,model,input_cost,output_cost,markup,key_enc,legacy_prices_migrated,
			billing_input_limit,billing_output_limit,billing_output_field) VALUES (?,?,?,?,0,0,?,?,1,?,?,?)`,
			id, item.Name, item.Endpoint, item.Model, item.Markup, ciphertext,
			item.BillingLimits.InputLimit, item.BillingLimits.OutputLimit, item.BillingLimits.OutputField)
		return err
	})
	item.KeyConfigured = err == nil
	return item, err
}

func (r *ModelRepository) Save(ctx context.Context, id int64, input ModelSettingsInput) (ModelSettings, error) {
	item := modelSettingsFromInput(input)
	item.ID = id
	if err := validateModelSettings(item); err != nil {
		return item, err
	}
	if err := validateBillingLimits(input.BillingLimits); err != nil {
		return item, err
	}
	if err := validateModelEndpoint(ctx, item.Endpoint, r.trustedEndpoint); err != nil {
		return item, err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return item, err
	}
	defer tx.Rollback() //nolint:errcheck // Commit ends the transaction.
	var oldEndpoint, ciphertext string
	err = tx.QueryRowContext(ctx, `SELECT endpoint,key_enc,COALESCE(billing_input_limit,0),billing_output_limit,billing_output_field
		FROM oa_model WHERE id=? FOR UPDATE`, id).Scan(&oldEndpoint, &ciphertext,
		&item.BillingLimits.InputLimit, &item.BillingLimits.OutputLimit, &item.BillingLimits.OutputField)
	if errors.Is(err, sql.ErrNoRows) {
		return item, ErrModelNotFound
	}
	if err != nil {
		return item, err
	}
	if strings.TrimSpace(input.APIKey) != "" || oldEndpoint != item.Endpoint || ciphertext == "" {
		ciphertext, err = r.sealKey(input.APIKey)
		if err != nil {
			return item, err
		}
	}
	if input.BillingLimits != nil {
		item.BillingLimits = *input.BillingLimits
	}
	_, err = tx.ExecContext(ctx, `UPDATE oa_model SET name=?,endpoint=?,model=?,markup=?,key_enc=?,
		billing_input_limit=?,billing_output_limit=?,billing_output_field=? WHERE id=?`,
		item.Name, item.Endpoint, item.Model, item.Markup, ciphertext,
		item.BillingLimits.InputLimit, item.BillingLimits.OutputLimit, item.BillingLimits.OutputField, id)
	if err != nil {
		return item, err
	}
	item.KeyConfigured = true
	return item, tx.Commit()
}

func (r *ModelRepository) sealKey(value string) (string, error) {
	key := strings.TrimSpace(value)
	if key == "" {
		return "", ErrModelKeyRequired
	}
	if len(key) > 4096 || strings.ContainsAny(key, "\r\n") {
		return "", ErrModelKeyInvalid
	}
	return r.box.Seal(key)
}

func (r *ModelRepository) Activate(ctx context.Context, id int64) error {
	return r.BindModel(ctx, OfficialEditor, id)
}

func (r *ModelRepository) BindModel(ctx context.Context, role AgentRole, id int64) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // Commit ends the transaction.
	var item ModelSettings
	var ciphertext string
	err = tx.QueryRowContext(ctx, `SELECT name,endpoint,model,markup,key_enc
		FROM oa_model WHERE id=? FOR UPDATE`, id).Scan(&item.Name, &item.Endpoint, &item.Model, &item.Markup, &ciphertext)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrModelNotFound
	}
	if err != nil {
		return err
	}
	if err := validateModelSettings(item); err != nil {
		return err
	}
	if ciphertext == "" {
		return ErrModelKeyRequired
	}
	if _, err := r.box.Open(ciphertext); err != nil {
		return err
	}
	if err := validateModelEndpoint(ctx, item.Endpoint, r.trustedEndpoint); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO oa_model_selection (id,model_id) VALUES (?,?)
		ON DUPLICATE KEY UPDATE model_id=?`, role, id, id); err != nil {
		return err
	}
	return tx.Commit()
}
