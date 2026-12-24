package oaedit

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	ErrAgentNotFound = errors.New("Agent 不存在")
	ErrAgentInput    = errors.New("请检查 Agent 名称、角色、模型和提示词配置")
	ErrAgentChanged  = errors.New("该角色的启用项已变更，请重新确认")
	ErrAgentInUse    = errors.New("请先停用此 Agent")
	ErrAgentInactive = errors.New("该角色暂未启用 Agent")
	ErrAgentBilling  = errors.New("请先在 AI 模型定价中设置该模型的有效文本价格")
	ErrAIReferenced  = errors.New("此配置仍在使用，请先解除引用")
)

type agentRoleOption struct {
	id        AgentRole
	operation string
	label     string
	skillID   int64
	seed      agentSeed
}

// agentSeed names the per-role prompts seeded by develop.sql.
type agentSeed struct {
	persona, work, skill int64
	rules                []int64
}

var agentRoles = []agentRoleOption{
	{OfficialEditor, "write", "公众号编辑", -4, agentSeed{-21, -31, -51, []int64{-42, -41}}},
	{-2, "format", "排版", -6, agentSeed{-22, -32, -52, []int64{-42}}},
	{-3, "continue", "续写", -5, agentSeed{-23, -33, -53, []int64{-42, -41}}},
	{-4, "review", "审稿", -7, agentSeed{-24, -34, -54, []int64{-42}}},
	{-5, "chat", "对话", 0, agentSeed{}},
}

func RoleForOperation(operation string) (AgentRole, bool) {
	for _, role := range agentRoles {
		if role.operation == operation {
			return role.id, true
		}
	}
	return 0, false
}

func (r AgentRole) operation() string {
	for _, option := range agentRoles {
		if option.id == r {
			return option.operation
		}
	}
	return ""
}

type AgentInput struct {
	Name            string   `json:"name"`
	Role            string   `json:"role"`
	ProviderID      int64    `json:"provider_id,string"`
	Model           string   `json:"model"`
	ModelName       string   `json:"model_name"`
	PersonaID       int64    `json:"persona_id,string"`
	WorkID          int64    `json:"work_id,string"`
	RuleIDs         []string `json:"rule_ids"`
	SkillIDs        []string `json:"skill_ids"`
	ExpectedVersion *int     `json:"expected_version,omitempty"`
}

type AgentSummary struct {
	AgentInput
	ID           int64     `json:"id,string"`
	ProviderName string    `json:"provider_name"`
	Enabled      bool      `json:"enabled"`
	Version      int64     `json:"version"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type AgentRoleStatus struct {
	Role     string `json:"role"`
	Name     string `json:"name"`
	ActiveID *int64 `json:"active_id,string"`
}

type AgentList struct {
	Items []AgentSummary    `json:"items"`
	Roles []AgentRoleStatus `json:"roles"`
}

type AgentRuntime struct {
	AgentID       int64
	ProviderID    int64
	UpstreamModel string
	Model         Model
	Selected      SelectedModel
	Prompts       PromptSnapshot
}

type AgentRepository struct{ models *ModelRepository }

func NewAgentRepository(models *ModelRepository) *AgentRepository {
	return &AgentRepository{models: models}
}

// aiWrite serializes infrequent AI configuration changes across all roles and shared assets.
func (r *ModelRepository) aiWrite(ctx context.Context, write func(*sql.Tx) error) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // Successful commit ends the transaction.
	if err := LockAgentConfiguration(ctx, tx); err != nil {
		return err
	}
	if err := write(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *AgentRepository) List(ctx context.Context) (AgentList, error) {
	list := AgentList{Items: []AgentSummary{}, Roles: []AgentRoleStatus{}}
	tx, err := r.models.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return list, err
	}
	defer tx.Rollback() //nolint:errcheck // Read-only snapshot.
	for _, role := range agentRoles {
		item := AgentRoleStatus{Role: role.operation, Name: role.label}
		if err := tx.QueryRowContext(ctx, `SELECT active_agent_id FROM oa_ai_role WHERE id=?`, role.id).Scan(&item.ActiveID); err != nil {
			return list, err
		}
		list.Roles = append(list.Roles, item)
	}
	rows, err := tx.QueryContext(ctx, agentSelect+` ORDER BY a.name,a.id`)
	if err != nil {
		return list, err
	}
	defer rows.Close() //nolint:errcheck // Read-only cursor.
	for rows.Next() {
		item, err := scanAgent(rows)
		if err != nil {
			return list, err
		}
		list.Items = append(list.Items, item)
	}
	return list, rows.Err()
}

const agentSelect = `SELECT a.id,a.role_id,a.name,a.provider_id,provider.name,a.model,a.model_name,a.persona_id,a.work_id,
	a.rule_ids,a.skill_ids,COALESCE(r.active_agent_id=a.id,0),a.version,a.updated_at
	FROM oa_ai_agent a JOIN oa_ai_provider provider ON provider.id=a.provider_id JOIN oa_ai_role r ON r.id=a.role_id`

func scanAgent(row interface{ Scan(...any) error }) (AgentSummary, error) {
	var item AgentSummary
	var role AgentRole
	var rules, skills []byte
	if err := row.Scan(&item.ID, &role, &item.Name, &item.ProviderID, &item.ProviderName, &item.Model, &item.ModelName,
		&item.PersonaID, &item.WorkID, &rules, &skills, &item.Enabled, &item.Version, &item.UpdatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = ErrAgentNotFound
		}
		return item, err
	}
	item.Role = role.operation()
	var err error
	if item.RuleIDs, err = decodeAIIDs(rules); err != nil {
		return item, err
	}
	item.SkillIDs, err = decodeAIIDs(skills)
	return item, err
}

func decodeAIIDs(raw []byte) ([]string, error) {
	var ids []int64
	if err := json.Unmarshal(raw, &ids); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, strconv.FormatInt(id, 10))
	}
	return out, nil
}

func parseAIIDs(values []string) ([]int64, error) {
	return stringsToIDs(values)
}

func (r *AgentRepository) Save(ctx context.Context, id int64, in AgentInput) (AgentSummary, error) {
	var out AgentSummary
	role, ok := RoleForOperation(in.Role)
	in.Name, in.Model, in.ModelName = strings.TrimSpace(in.Name), strings.TrimSpace(in.Model), strings.TrimSpace(in.ModelName)
	if !ok || in.Name == "" || utf8.RuneCountInString(in.Name) > 80 || in.ProviderID == 0 || !validUpstreamModel(in.Model) ||
		utf8.RuneCountInString(in.ModelName) > 160 || in.PersonaID == 0 || in.WorkID == 0 || len(in.SkillIDs) == 0 {
		return out, ErrAgentInput
	}
	if in.ModelName == "" {
		in.ModelName = in.Model
	}
	rules, err := parseAIIDs(in.RuleIDs)
	if err != nil {
		return out, err
	}
	skills, err := parseAIIDs(in.SkillIDs)
	if err != nil {
		return out, err
	}
	rulesJSON, _ := json.Marshal(rules)
	skillsJSON, _ := json.Marshal(skills)
	err = r.models.aiWrite(ctx, func(tx *sql.Tx) error {
		var providerName string
		if err := tx.QueryRowContext(ctx, `SELECT name FROM oa_ai_provider WHERE id=?`, in.ProviderID).Scan(&providerName); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrProviderNotFound
			}
			return err
		}
		var old AgentSummary
		if id != 0 {
			var err error
			old, err = scanAgent(tx.QueryRowContext(ctx, agentSelect+` WHERE a.id=?`, id))
			if err != nil {
				return err
			}
			if in.ExpectedVersion != nil && *in.ExpectedVersion != int(old.Version) {
				return ErrAgentChanged
			}
			if in.Role != old.Role {
				return ErrAgentInput
			}
		}
		out = AgentSummary{AgentInput: in, ID: id, ProviderName: providerName, Enabled: old.Enabled, Version: old.Version + 1}
		_, err = readAgentPrompts(ctx, tx, out)
		if err != nil {
			return err
		}
		if old.Enabled {
			if old.ProviderID != in.ProviderID || old.Model != in.Model {
				if err := checkAgentBilling(ctx, tx, in.ProviderID, in.Model); err != nil {
					return err
				}
			}
		}
		args := []any{in.Name, in.ProviderID, in.Model, in.ModelName, in.PersonaID, in.WorkID, rulesJSON, skillsJSON}
		if id != 0 {
			_, err = tx.ExecContext(ctx, `UPDATE oa_ai_agent SET name=?,provider_id=?,model=?,model_name=?,persona_id=?,work_id=?,rule_ids=?,skill_ids=?,version=version+1,updated_at=CURRENT_TIMESTAMP(6) WHERE id=?`, append(args, id)...)
			if err != nil {
				return err
			}
			return tx.QueryRowContext(ctx, `SELECT updated_at FROM oa_ai_agent WHERE id=?`, id).Scan(&out.UpdatedAt)
		}
		return r.models.ids.Insert(ctx, "oa_ai_agent", func(id int64) error {
			out.ID = id
			if _, err := tx.ExecContext(ctx, `INSERT INTO oa_ai_agent
				(name,provider_id,model,model_name,persona_id,work_id,rule_ids,skill_ids,id,role_id) VALUES (?,?,?,?,?,?,?,?,?,?)`, append(args, id, role)...); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE oa_ai_role SET legacy_seed_done=1 WHERE id=?`, OfficialEditor); err != nil {
				return err
			}
			return tx.QueryRowContext(ctx, `SELECT updated_at FROM oa_ai_agent WHERE id=?`, id).Scan(&out.UpdatedAt)
		})
	})
	return out, err
}

func (r *AgentRepository) SetActive(ctx context.Context, id int64, enabled bool, expectedActiveID *int64) (*int64, error) {
	var previous *int64
	err := r.models.aiWrite(ctx, func(tx *sql.Tx) error {
		item, err := scanAgent(tx.QueryRowContext(ctx, agentSelect+` WHERE a.id=?`, id))
		if err != nil {
			return err
		}
		role, _ := RoleForOperation(item.Role)
		if err := tx.QueryRowContext(ctx, `SELECT active_agent_id FROM oa_ai_role WHERE id=?`, role).Scan(&previous); err != nil {
			return err
		}
		if nullableID(previous) != nullableID(expectedActiveID) || !enabled && !item.Enabled {
			return ErrAgentChanged
		}
		var next *int64
		if enabled {
			provider, err := readProvider(ctx, tx, item.ProviderID)
			if err != nil {
				return err
			}
			if _, err := r.models.providerModel(provider, item.Model); err != nil {
				return err
			}
			_, err = readAgentPrompts(ctx, tx, item)
			if err != nil {
				return err
			}
			if err := checkAgentBilling(ctx, tx, item.ProviderID, item.Model); err != nil {
				return err
			}
			next = &id
		}
		_, err = tx.ExecContext(ctx, `UPDATE oa_ai_role SET active_agent_id=? WHERE id=?`, next, role)
		if err != nil {
			return err
		}
		if enabled {
			if _, err := tx.ExecContext(ctx, `UPDATE oa_ai_agent SET version=version+1,updated_at=CURRENT_TIMESTAMP(6) WHERE id=?`, id); err != nil {
				return err
			}
			if previous != nil && *previous != id {
				if _, err := tx.ExecContext(ctx, `UPDATE oa_ai_agent SET version=version+1,updated_at=CURRENT_TIMESTAMP(6) WHERE id=?`, *previous); err != nil {
					return err
				}
			}
		} else {
			if _, err := tx.ExecContext(ctx, `UPDATE oa_ai_agent SET version=version+1,updated_at=CURRENT_TIMESTAMP(6) WHERE id=?`, id); err != nil {
				return err
			}
		}
		return nil
	})
	return previous, err
}

func nullableID(id *int64) int64 {
	if id != nil {
		return *id
	}
	return 0
}

func (r *AgentRepository) Delete(ctx context.Context, id int64) error {
	return r.models.aiWrite(ctx, func(tx *sql.Tx) error {
		item, err := scanAgent(tx.QueryRowContext(ctx, agentSelect+` WHERE a.id=?`, id))
		if err != nil {
			return err
		}
		if item.Enabled {
			return ErrAgentInUse
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM oa_ai_agent WHERE id=?`, id)
		return err
	})
}

func (r *AgentRepository) Available(ctx context.Context) (bool, error) {
	var available bool
	err := r.models.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM oa_ai_role WHERE active_agent_id IS NOT NULL)`).Scan(&available)
	return available, err
}

func (r *AgentRepository) Resolve(ctx context.Context, role AgentRole) (AgentRuntime, error) {
	var out AgentRuntime
	tx, err := r.models.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return out, err
	}
	defer tx.Rollback() //nolint:errcheck // Read-only snapshot.
	item, err := scanAgent(tx.QueryRowContext(ctx, agentSelect+` WHERE r.id=? AND r.active_agent_id=a.id`, role))
	if errors.Is(err, ErrAgentNotFound) {
		return out, ErrAgentInactive
	}
	if err != nil {
		return out, err
	}
	prompts, err := readAgentPrompts(ctx, tx, item)
	if err != nil {
		return out, err
	}
	connection, err := readProvider(ctx, tx, item.ProviderID)
	if err != nil {
		return out, err
	}
	model, err := r.models.providerModel(connection, item.Model)
	if err != nil {
		return out, err
	}
	selected, err := readAgentBilling(ctx, tx, item.ProviderID, item.Model)
	if err != nil && !errors.Is(err, ErrModelNotFound) {
		return out, err
	}
	selected.Client = model
	selected.Name = limitRunes(item.ModelName, 40)
	selected.AgentID, selected.AgentName = item.ID, item.Name
	selected.ProviderID, selected.ProviderName, selected.UpstreamModel = item.ProviderID, item.ProviderName, item.Model
	return AgentRuntime{AgentID: item.ID, ProviderID: item.ProviderID, UpstreamModel: item.Model,
		Model: model, Selected: selected, Prompts: prompts}, nil
}

func (r *AgentRepository) UpsertAgentByName(ctx context.Context, patch AgentPatch, expected *int) (AgentSummary, error) {
	return r.UpsertAgentAudited(ctx, patch, expected, nil)
}

func (r *AgentRepository) UpsertAgentAudited(ctx context.Context, patch AgentPatch, expected *int, audit ConfigAudit) (AgentSummary, error) {
	var out AgentSummary
	if !patch.NamePresent || strings.TrimSpace(patch.Name) == "" || utf8.RuneCountInString(strings.TrimSpace(patch.Name)) > 80 {
		return out, ErrAgentInput
	}
	name := strings.TrimSpace(patch.Name)
	var expectedProvider providerConnection
	var expectedModel string
	var expectedProviderFound bool
	var oldProviderID sql.NullInt64
	var oldModel sql.NullString
	if err := r.models.db.QueryRowContext(ctx, `SELECT a.provider_id,a.model FROM oa_ai_agent a WHERE a.name=?`, name).Scan(&oldProviderID, &oldModel); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	finalProviderID := int64(0)
	if oldProviderID.Valid {
		finalProviderID = oldProviderID.Int64
	}
	if patch.ProviderNamePresent {
		if err := r.models.db.QueryRowContext(ctx, `SELECT id FROM oa_ai_provider WHERE name=?`, strings.TrimSpace(patch.ProviderName)).Scan(&finalProviderID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return out, ErrProviderNotFound
			}
			return out, err
		}
	}
	expectedModel = oldModel.String
	if patch.ModelPresent {
		expectedModel = strings.TrimSpace(patch.Model)
	}
	pairChanges := !oldProviderID.Valid || !oldModel.Valid || finalProviderID != oldProviderID.Int64 || expectedModel != oldModel.String
	if pairChanges {
		if finalProviderID == 0 {
			return out, ErrProviderNotFound
		}
		var providerErr error
		expectedProvider, providerErr = readProvider(ctx, r.models.db, finalProviderID)
		if providerErr != nil {
			return out, providerErr
		}
		patch.ExpectedProviderID = finalProviderID
		patch.ExpectedProviderName = expectedProvider.Name
		patch.ExpectedProviderBaseURL = expectedProvider.BaseURL
		patch.ExpectedProviderProtocol = expectedProvider.Protocol
		expectedProviderFound = true
		catalog, err := r.models.providerModels(ctx, expectedProvider)
		if err != nil {
			return out, err
		}
		if !containsUpstreamModel(catalog, expectedModel) {
			return out, ErrModelNotFound
		}
	}
	err := r.models.aiWrite(ctx, func(tx *sql.Tx) error {
		var old AgentSummary
		var err error
		old, err = scanAgent(tx.QueryRowContext(ctx, agentSelect+` WHERE a.name=? FOR UPDATE`, name))
		if errors.Is(err, ErrAgentNotFound) {
			if expected != nil {
				return ErrAgentChanged
			}
			if !patch.RolePresent || !patch.ProviderNamePresent || !patch.ModelPresent || !patch.PersonaNamePresent || !patch.WorkNamePresent || !patch.SkillNamesPresent {
				return ErrAgentInput
			}
			old.Name = name
			old.Version = 0
		} else if err != nil {
			return err
		} else {
			if expected == nil || *expected != int(old.Version) {
				return ErrAgentChanged
			}
		}
		if old.ID != 0 && patch.RolePresent && patch.Role != old.Role {
			return ErrAgentInput
		}
		roleText := old.Role
		if patch.RolePresent {
			roleText = strings.TrimSpace(patch.Role)
		}
		role, ok := RoleForOperation(roleText)
		if !ok {
			return ErrAgentInput
		}
		providerID := old.ProviderID
		providerName := old.ProviderName
		if patch.ProviderNamePresent {
			providerName = strings.TrimSpace(patch.ProviderName)
			if err := tx.QueryRowContext(ctx, `SELECT id FROM oa_ai_provider WHERE name=?`, providerName).Scan(&providerID); errors.Is(err, sql.ErrNoRows) {
				return ErrProviderNotFound
			} else if err != nil {
				return err
			}
		}
		model := old.Model
		if patch.ModelPresent {
			model = strings.TrimSpace(patch.Model)
		}
		if !validUpstreamModel(model) {
			return ErrAgentInput
		}
		if old.ID == 0 || providerID != old.ProviderID || model != old.Model {
			// The provider catalog validates the binding. Local billing rows are
			// required only when activating an Agent under enabled billing.
			if !expectedProviderFound || model != expectedModel {
				return ErrAgentChanged
			}
			current, err := readProvider(ctx, tx, providerID)
			if err != nil {
				return err
			}
			if current.ID != expectedProvider.ID || current.Name != expectedProvider.Name || current.BaseURL != expectedProvider.BaseURL || current.Protocol != expectedProvider.Protocol || current.key != expectedProvider.key || current.legacyEndpoint != expectedProvider.legacyEndpoint {
				return ErrAgentChanged
			}
		}
		modelName := old.ModelName
		if patch.ModelNamePresent {
			modelName = strings.TrimSpace(patch.ModelName)
		} else if patch.ModelPresent {
			modelName = model
		}
		if modelName == "" {
			modelName = model
		}
		if utf8.RuneCountInString(modelName) > 160 {
			return ErrAgentInput
		}
		personaID, err := resolveAssetID(ctx, tx, "persona", old.PersonaID, patch.PersonaNamePresent, patch.PersonaName)
		if err != nil {
			return err
		}
		workID, err := resolveAssetID(ctx, tx, "work", old.WorkID, patch.WorkNamePresent, patch.WorkName)
		if err != nil {
			return err
		}
		ruleIDs, err := resolveAssetIDs(ctx, tx, "rule", old.RuleIDs, patch.RuleNamesPresent, patch.RuleNames)
		if err != nil {
			return err
		}
		skillIDs, err := resolveAssetIDs(ctx, tx, "skill", old.SkillIDs, patch.SkillNamesPresent, patch.SkillNames)
		if err != nil {
			return err
		}
		if len(skillIDs) == 0 {
			return ErrAgentInput
		}
		candidate := AgentSummary{AgentInput: AgentInput{Name: name, Role: roleText, ProviderID: providerID, Model: model, ModelName: modelName, PersonaID: personaID, WorkID: workID, RuleIDs: stringifyIDs(ruleIDs), SkillIDs: stringifyIDs(skillIDs)}, ProviderName: providerName, Enabled: old.Enabled, Version: old.Version + 1}
		if patch.EnabledPresent {
			candidate.Enabled = patch.Enabled
		}
		_, err = readAgentPrompts(ctx, tx, candidate)
		if err != nil {
			return err
		}
		if candidate.Enabled {
			provider, err := readProvider(ctx, tx, providerID)
			if err != nil {
				return err
			}
			if _, err := r.models.providerModel(provider, model); err != nil {
				return err
			}
			if err := checkAgentBilling(ctx, tx, providerID, model); err != nil {
				return err
			}
		}
		rulesJSON, _ := json.Marshal(ruleIDs)
		skillsJSON, _ := json.Marshal(skillIDs)
		if old.ID == 0 {
			if err := r.models.ids.Insert(ctx, "oa_ai_agent", func(id int64) error {
				candidate.ID = id
				_, err := tx.ExecContext(ctx, `INSERT INTO oa_ai_agent(id,role_id,name,provider_id,model,model_name,persona_id,work_id,rule_ids,skill_ids,version) VALUES(?,?,?,?,?,?,?,?,?,?,1)`, id, role, name, providerID, model, modelName, personaID, workID, rulesJSON, skillsJSON)
				return err
			}); err != nil {
				return err
			}
		} else {
			if _, err := tx.ExecContext(ctx, `UPDATE oa_ai_agent SET provider_id=?,model=?,model_name=?,persona_id=?,work_id=?,rule_ids=?,skill_ids=?,version=version+1,updated_at=CURRENT_TIMESTAMP(6) WHERE id=?`, providerID, model, modelName, personaID, workID, rulesJSON, skillsJSON, old.ID); err != nil {
				return err
			}
			candidate.ID = old.ID
		}
		if patch.EnabledPresent {
			if !patch.ExpectedActiveIDPresent {
				return ErrAgentInput
			}
			var active *int64
			if err := tx.QueryRowContext(ctx, `SELECT active_agent_id FROM oa_ai_role WHERE id=? FOR UPDATE`, role).Scan(&active); err != nil {
				return err
			}
			if nullableID(active) != nullableID(patch.ExpectedActiveID) {
				return ErrAgentChanged
			}
			if expectedProviderFound {
				current, err := readProvider(ctx, tx, patch.ExpectedProviderID)
				if err != nil || current.Name != patch.ExpectedProviderName || current.BaseURL != patch.ExpectedProviderBaseURL || current.Protocol != patch.ExpectedProviderProtocol {
					return ErrAgentChanged
				}
			}
			if candidate.Enabled {
				if active != nil && *active != candidate.ID {
					if _, err := tx.ExecContext(ctx, `UPDATE oa_ai_agent SET version=version+1,updated_at=CURRENT_TIMESTAMP(6) WHERE id=?`, *active); err != nil {
						return err
					}
				}
				if _, err := tx.ExecContext(ctx, `UPDATE oa_ai_role SET active_agent_id=? WHERE id=?`, candidate.ID, role); err != nil {
					return err
				}
			} else if active != nil && *active == candidate.ID {
				if _, err := tx.ExecContext(ctx, `UPDATE oa_ai_role SET active_agent_id=NULL WHERE id=?`, role); err != nil {
					return err
				}
			}
		}
		candidate.UpdatedAt = time.Now()
		out = candidate
		return recordConfigWrite(tx, audit, candidate.ID)
	})
	return out, err
}

func containsUpstreamModel(models []UpstreamModel, wanted string) bool {
	for _, model := range models {
		if model.ID == wanted {
			return true
		}
	}
	return false
}
func resolveAssetID(ctx context.Context, tx *sql.Tx, kind string, current int64, present bool, name string) (int64, error) {
	if !present {
		return current, nil
	}
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM oa_prompt WHERE kind=? AND name=? AND content IS NOT NULL`, kind, strings.TrimSpace(name)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrPromptNotFound
	}
	return id, err
}

func resolveAssetIDs(ctx context.Context, tx *sql.Tx, kind string, current []string, present bool, names []string) ([]int64, error) {
	if !present {
		return stringsToIDs(current)
	}
	ids := make([]int64, 0, len(names))
	for _, name := range names {
		id, err := resolveAssetID(ctx, tx, kind, 0, true, name)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func stringsToIDs(values []string) ([]int64, error) {
	ids := make([]int64, 0, len(values))
	seen := make(map[int64]bool, len(values))
	for _, value := range values {
		id, err := strconv.ParseInt(value, 10, 64)
		if err != nil || id == 0 || seen[id] {
			return nil, ErrAgentInput
		}
		seen[id] = true
		ids = append(ids, id)
	}
	return ids, nil
}

func stringifyIDs(ids []int64) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, strconv.FormatInt(id, 10))
	}
	return out
}

func readAgentPrompts(ctx context.Context, tx *sql.Tx, item AgentSummary) (PromptSnapshot, error) {
	rules, err := parseAIIDs(item.RuleIDs)
	if err != nil {
		return PromptSnapshot{}, err
	}
	skills, err := parseAIIDs(item.SkillIDs)
	if err != nil {
		return PromptSnapshot{}, err
	}
	wanted := map[int64]string{item.PersonaID: "persona", item.WorkID: "work"}
	if len(wanted) != 2 || len(skills) == 0 {
		return PromptSnapshot{}, ErrAgentInput
	}
	for _, id := range rules {
		wanted[id] = "rule"
	}
	for _, id := range skills {
		wanted[id] = "skill"
	}
	if len(wanted) != 2+len(rules)+len(skills) {
		return PromptSnapshot{}, ErrAgentInput
	}
	ids := make([]int64, 0, len(wanted))
	ids = append(ids, item.PersonaID, item.WorkID)
	ids = append(ids, rules...)
	ids = append(ids, skills...)
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
	}
	placeholders := strings.Repeat("?,", len(ids)-1) + "?"
	rows, err := tx.QueryContext(ctx, `SELECT id,kind,content FROM oa_prompt WHERE content IS NOT NULL AND id IN (`+placeholders+`)`, args...)
	if err != nil {
		return PromptSnapshot{}, err
	}
	defer rows.Close() //nolint:errcheck // Read-only cursor.
	var ruleText = make(map[int64]string, len(rules))
	var skillText = make(map[int64]string, len(skills))
	var personaText, workText string
	for rows.Next() {
		var id int64
		var kind, content string
		if err := rows.Scan(&id, &kind, &content); err != nil {
			return PromptSnapshot{}, err
		}
		if strings.TrimSpace(content) == "" {
			return PromptSnapshot{}, fmt.Errorf("%w：%s %d", ErrPromptMissing, kind, id)
		}
		if wanted[id] != kind {
			return PromptSnapshot{}, ErrAgentInput
		}
		delete(wanted, id)
		switch kind {
		case "persona":
			personaText = content
		case "work":
			workText = content
		case "rule":
			ruleText[id] = content
		case "skill":
			skillText[id] = content
		}
	}
	if err := rows.Err(); err != nil {
		return PromptSnapshot{}, err
	}
	for id, kind := range wanted {
		return PromptSnapshot{}, fmt.Errorf("%w：%s %d", ErrPromptMissing, kind, id)
	}
	out := PromptSnapshot{Persona: personaText, Work: workText, Skills: map[string]string{}}
	for _, id := range rules {
		out.Rules = append(out.Rules, ruleText[id])
	}
	var skillsBody []string
	for _, id := range skills {
		skillsBody = append(skillsBody, skillText[id])
	}
	out.Skills[item.Role] = strings.Join(skillsBody, "\n\n")
	out.Fragments, err = ReadFragments(ctx, tx, item.Role)
	if err != nil {
		return PromptSnapshot{}, err
	}
	return out, validateAgentLength(out, item.Role)
}

// PreviewAgentPrompt validates the stored prompt bindings in one read-only
// snapshot. It does not resolve model credentials or include customer input.
func PreviewAgentPrompt(ctx context.Context, db *sql.DB, id int64) (string, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return "", err
	}
	defer tx.Rollback() //nolint:errcheck // Read-only snapshot.
	item, err := scanAgent(tx.QueryRowContext(ctx, agentSelect+` WHERE a.id=?`, id))
	if err != nil {
		return "", err
	}
	prompts, err := readAgentPrompts(ctx, tx, item)
	if err != nil {
		return "", err
	}
	return prompts.systemPrompt(item.Role), nil
}
