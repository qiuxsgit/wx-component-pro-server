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
	ErrModelPrice       = errors.New("请输入有效的成本与加价倍率，价格最多八位小数，倍率最低为 1")
)

var modelDecimal = regexp.MustCompile(`^(0|[1-9][0-9]{0,9})(\.[0-9]{1,8})?$`)

func validModelDecimal(value string) bool { return modelDecimal.MatchString(value) }

type ModelSettingsInput struct {
	Name       string `json:"name"`
	Endpoint   string `json:"endpoint"`
	Model      string `json:"model"`
	InputCost  string `json:"input_cost"`
	OutputCost string `json:"output_cost"`
	Markup     string `json:"markup"`
	APIKey     string `json:"api_key"`
}

type ModelSettings struct {
	ID            int64  `json:"id,string"`
	Name          string `json:"name"`
	Endpoint      string `json:"endpoint"`
	Model         string `json:"model"`
	InputCost     string `json:"input_cost"`
	OutputCost    string `json:"output_cost"`
	Markup        string `json:"markup"`
	KeyConfigured bool   `json:"key_configured"`
}

type ModelList struct {
	Items        []ModelSettings `json:"items"`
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
	list := ModelList{Items: make([]ModelSettings, 0), CurrentModel: r.legacyName}
	rows, err := r.db.QueryContext(ctx, `SELECT m.id, m.name, m.endpoint, m.model, m.input_cost, m.output_cost, m.markup,
	    m.key_enc <> '', COALESCE(s.model_id = m.id, 0)
		FROM oa_model m CROSS JOIN oa_model_selection s WHERE s.id = -1 ORDER BY m.name,m.id`)
	if err != nil {
		return list, err
	}
	defer rows.Close() //nolint:errcheck // Read-only query.
	for rows.Next() {
		var item ModelSettings
		var active bool
		if err := rows.Scan(&item.ID, &item.Name, &item.Endpoint, &item.Model, &item.InputCost, &item.OutputCost, &item.Markup, &item.KeyConfigured, &active); err != nil {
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

func (r *ModelRepository) CurrentName(ctx context.Context) (string, error) {
	var name sql.NullString
	err := r.db.QueryRowContext(ctx, `SELECT m.name FROM oa_model_selection s LEFT JOIN oa_model m ON m.id=s.model_id
		WHERE s.id = -1`).Scan(&name)
	if err != nil {
		return "", err
	}
	if name.Valid {
		return name.String, nil
	}
	return r.legacyName, nil
}

func (r *ModelRepository) Current(ctx context.Context) (Model, error) {
	var endpoint, model, ciphertext sql.NullString
	err := r.db.QueryRowContext(ctx, `SELECT m.endpoint,m.model,m.key_enc
		FROM oa_model_selection s LEFT JOIN oa_model m ON m.id=s.model_id WHERE s.id = -1`).Scan(&endpoint, &model, &ciphertext)
	if err != nil {
		return nil, err
	}
	if !endpoint.Valid {
		return r.legacy, nil
	}
	_, trusted, err := parseModelEndpoint(endpoint.String, r.trustedEndpoint)
	if err != nil {
		return nil, err
	}
	key, err := r.box.Open(ciphertext.String)
	if err != nil {
		return nil, err
	}
	client := r.publicClient
	if trusted {
		client = nil
	}
	return NewClient(endpoint.String, key, model.String, client), nil
}

func validateModelSettings(item ModelSettings) error {
	if item.Name == "" || utf8.RuneCountInString(item.Name) > 40 ||
		item.Model == "" || utf8.RuneCountInString(item.Model) > 128 ||
		item.Endpoint == "" || len(item.Endpoint) > 1024 {
		return ErrModelInput
	}
	if !validModelDecimal(item.InputCost) || !validModelDecimal(item.OutputCost) ||
		!validModelDecimal(item.Markup) || strings.HasPrefix(item.Markup, "0") {
		return ErrModelPrice
	}
	return nil
}

func modelSettingsFromInput(in ModelSettingsInput) ModelSettings {
	return ModelSettings{
		Name: strings.TrimSpace(in.Name), Model: strings.TrimSpace(in.Model), Endpoint: strings.TrimSpace(in.Endpoint),
		InputCost: strings.TrimSpace(in.InputCost), OutputCost: strings.TrimSpace(in.OutputCost), Markup: strings.TrimSpace(in.Markup),
	}
}

func (r *ModelRepository) Create(ctx context.Context, input ModelSettingsInput) (ModelSettings, error) {
	item := modelSettingsFromInput(input)
	if err := validateModelSettings(item); err != nil {
		return item, err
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
		_, err := r.db.ExecContext(ctx, `INSERT INTO oa_model (id,name,endpoint,model,input_cost,output_cost,markup,key_enc)
			VALUES (?,?,?,?,?,?,?,?)`, id, item.Name, item.Endpoint, item.Model, item.InputCost, item.OutputCost, item.Markup, ciphertext)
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
	if err := validateModelEndpoint(ctx, item.Endpoint, r.trustedEndpoint); err != nil {
		return item, err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return item, err
	}
	defer tx.Rollback() //nolint:errcheck // Commit ends the transaction.
	var oldEndpoint, ciphertext string
	err = tx.QueryRowContext(ctx, "SELECT endpoint,key_enc FROM oa_model WHERE id=? FOR UPDATE", id).Scan(&oldEndpoint, &ciphertext)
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
	_, err = tx.ExecContext(ctx, `UPDATE oa_model SET name=?,endpoint=?,model=?,input_cost=?,output_cost=?,markup=?,key_enc=? WHERE id=?`,
		item.Name, item.Endpoint, item.Model, item.InputCost, item.OutputCost, item.Markup, ciphertext, id)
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
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // Commit ends the transaction.
	var item ModelSettings
	var ciphertext string
	err = tx.QueryRowContext(ctx, `SELECT name,endpoint,model,input_cost,output_cost,markup,key_enc
		FROM oa_model WHERE id=? FOR UPDATE`, id).Scan(&item.Name, &item.Endpoint, &item.Model, &item.InputCost, &item.OutputCost, &item.Markup, &ciphertext)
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
	if _, err := tx.ExecContext(ctx, "UPDATE oa_model_selection SET model_id=? WHERE id=-1", id); err != nil {
		return err
	}
	return tx.Commit()
}
