package oaedit

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

var ErrAssetInput = errors.New("请填写配置名称和正文，正文最多 4000 字符")

func normalizeAssetContent(content string) (string, error) {
	content = strings.TrimSpace(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(content))
	if content == "" || utf8.RuneCountInString(content) > 4000 {
		return "", ErrAssetInput
	}
	return content, nil
}

type AgentAsset struct {
	ID         int64     `json:"id,string"`
	Kind       string    `json:"kind"`
	Name       string    `json:"name"`
	Content    string    `json:"content"`
	References int       `json:"references"`
	Version    int       `json:"version"`
	UpdatedAt  time.Time `json:"updated_at"`
}

func validAssetKind(kind string) bool {
	return kind == "persona" || kind == "work" || kind == "rule" || kind == "skill"
}

const assetReferences = `a.persona_id=p.id OR a.work_id=p.id OR
	JSON_CONTAINS(a.rule_ids,CAST(p.id AS JSON)) OR JSON_CONTAINS(a.skill_ids,CAST(p.id AS JSON))`

func (r *AgentRepository) ListAssets(ctx context.Context, kind string) ([]AgentAsset, error) {
	if !validAssetKind(kind) {
		return nil, ErrAssetInput
	}
	rows, err := r.models.db.QueryContext(ctx, `SELECT p.id,p.kind,p.name,p.content,
		(SELECT COUNT(*) FROM oa_ai_agent a WHERE `+assetReferences+`),
		COALESCE((SELECT MAX(hv.version) FROM oa_prompt_version hv WHERE hv.prompt_id=p.id),0),
		(SELECT MAX(hv.created_at) FROM oa_prompt_version hv WHERE hv.prompt_id=p.id)
		FROM oa_prompt p
		WHERE p.kind=? AND p.content IS NOT NULL ORDER BY p.id`, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // Read-only cursor.
	items := []AgentAsset{}
	for rows.Next() {
		var item AgentAsset
		var updated sql.NullTime
		if err := rows.Scan(&item.ID, &item.Kind, &item.Name, &item.Content, &item.References, &item.Version, &updated); err != nil {
			return nil, err
		}
		if updated.Valid {
			item.UpdatedAt = updated.Time
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func assetRefCount(ctx context.Context, tx *sql.Tx, id int64, kind string) (int, error) {
	var refs int
	err := tx.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM oa_ai_agent a WHERE `+assetReferences+`)
		FROM oa_prompt p WHERE p.id=? AND p.kind=? AND p.content IS NOT NULL`, id, kind).Scan(&refs)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrPromptNotFound
	}
	return refs, err
}

func (r *AgentRepository) SaveAsset(ctx context.Context, id int64, kind, name, content string) (AgentAsset, error) {
	name = strings.TrimSpace(name)
	body, err := normalizeAssetContent(content)
	if !validAssetKind(kind) || name == "" || utf8.RuneCountInString(name) > 40 || err != nil {
		return AgentAsset{ID: id, Kind: kind, Name: name}, ErrAssetInput
	}
	var out AgentAsset
	err = r.models.aiWrite(ctx, func(tx *sql.Tx) error {
		if id == 0 {
			out = AgentAsset{Kind: kind, Name: name, Content: body, Version: 1, UpdatedAt: time.Now()}
			return r.models.ids.Insert(ctx, "oa_prompt", func(newID int64) error {
				out.ID = newID
				versionID, err := r.models.ids.Next(ctx, "oa_prompt_version")
				if err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO oa_prompt_version(id,prompt_id,version,content) VALUES(?,?,1,?)`, versionID, newID, body); err != nil {
					return err
				}
				_, err = tx.ExecContext(ctx, `INSERT INTO oa_prompt(id,kind,name,content,current_version_id) VALUES(?,?,?,?,?)`, newID, kind, name, body, versionID)
				return err
			})
		}
		var currentContent sql.NullString
		var version int
		var updated sql.NullTime
		var references int
		if err := tx.QueryRowContext(ctx, `SELECT p.content,COALESCE((SELECT MAX(hv.version) FROM oa_prompt_version hv WHERE hv.prompt_id=p.id),0),(SELECT MAX(hv.created_at) FROM oa_prompt_version hv WHERE hv.prompt_id=p.id),
			(SELECT COUNT(*) FROM oa_ai_agent a WHERE `+assetReferences+`)
			FROM oa_prompt p WHERE p.id=? AND p.kind=? FOR UPDATE`, id, kind).
			Scan(&currentContent, &version, &updated, &references); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrPromptNotFound
			}
			return err
		}
		if err := checkSharedAssetLengthWithContent(ctx, tx, id, body); err != nil {
			return err
		}
		versionID, err := r.models.ids.Next(ctx, "oa_prompt_version")
		if err != nil {
			return err
		}
		next := version + 1
		if _, err := tx.ExecContext(ctx, `INSERT INTO oa_prompt_version(id,prompt_id,version,content) VALUES(?,?,?,?)`, versionID, id, next, body); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE oa_prompt SET name=?,content=?,current_version_id=? WHERE id=?`, name, body, versionID, id); err != nil {
			return err
		}
		out = AgentAsset{ID: id, Kind: kind, Name: name, Content: body, References: references, Version: next, UpdatedAt: time.Now()}
		return nil
	})
	return out, err
}

func checkSharedAssetLengthWithContent(ctx context.Context, tx *sql.Tx, id int64, replacement string) error {
	rows, err := tx.QueryContext(ctx, agentSelect+` JOIN oa_prompt p ON p.id=? WHERE r.active_agent_id=a.id AND (`+assetReferences+`)`, id)
	if err != nil {
		return err
	}
	defer rows.Close() //nolint:errcheck // Read-only cursor.
	var active []AgentSummary
	for rows.Next() {
		item, err := scanAgent(rows)
		if err != nil {
			return err
		}
		active = append(active, item)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, item := range active {
		prompts, err := readAgentPrompts(ctx, tx, item)
		if err != nil {
			return err
		}
		if replacement != "" {
			if item.PersonaID == id {
				prompts.Persona = replacement
			}
			if item.WorkID == id {
				prompts.Work = replacement
			}
			rules, err := stringsToIDs(item.RuleIDs)
			if err != nil {
				return err
			}
			ruleBodies := make([]string, 0, len(rules))
			for _, ruleID := range rules {
				var ruleBody string
				if err := tx.QueryRowContext(ctx, `SELECT content FROM oa_prompt WHERE id=? AND kind='rule' AND content IS NOT NULL`, ruleID).Scan(&ruleBody); err != nil {
					return err
				}
				if ruleID == id {
					ruleBody = replacement
				}
				ruleBodies = append(ruleBodies, ruleBody)
			}
			prompts.Rules = ruleBodies
			skills, err := stringsToIDs(item.SkillIDs)
			if err != nil {
				return err
			}
			skillBodies := make([]string, 0, len(skills))
			for _, skillID := range skills {
				var skillBody string
				if err := tx.QueryRowContext(ctx, `SELECT content FROM oa_prompt WHERE id=? AND content IS NOT NULL`, skillID).Scan(&skillBody); err != nil {
					return err
				}
				if skillID == id {
					skillBody = replacement
				}
				skillBodies = append(skillBodies, skillBody)
			}
			prompts.Skills[item.Role] = strings.Join(skillBodies, "\n\n")
		}
		if err := validateAgentLength(prompts, item.Role); err != nil {
			return err
		}
	}
	return nil
}

func (r *AgentRepository) UpsertAssetByName(ctx context.Context, kind string, patch AssetPatch, expected *int) (AssetUpsertResult, error) {
	return r.UpsertAssetAudited(ctx, kind, patch, expected, nil)
}

func (r *AgentRepository) UpsertAssetAudited(ctx context.Context, kind string, patch AssetPatch, expected *int, audit ConfigAudit) (AssetUpsertResult, error) {
	var out AssetUpsertResult
	if !validAssetKind(kind) || !patch.NamePresent || strings.TrimSpace(patch.Name) == "" || utf8.RuneCountInString(strings.TrimSpace(patch.Name)) > 40 {
		return out, ErrAssetInput
	}
	name := strings.TrimSpace(patch.Name)
	err := r.models.aiWrite(ctx, func(tx *sql.Tx) error {
		var item AgentAsset
		var content sql.NullString
		var updated sql.NullTime
		err := tx.QueryRowContext(ctx, `SELECT p.id,p.kind,p.name,p.content,
			(SELECT COUNT(*) FROM oa_ai_agent a WHERE `+assetReferences+`),
			COALESCE((SELECT MAX(hv.version) FROM oa_prompt_version hv WHERE hv.prompt_id=p.id),0),
			(SELECT MAX(hv.created_at) FROM oa_prompt_version hv WHERE hv.prompt_id=p.id)
			FROM oa_prompt p WHERE p.kind=? AND p.name=? FOR UPDATE`, kind, name).Scan(&item.ID, &item.Kind, &item.Name, &content, &item.References, &out.Version, &updated)
		if errors.Is(err, sql.ErrNoRows) {
			if expected != nil || !patch.ContentPresent {
				return ErrPromptConflict
			}
			body, err := normalizeAssetContent(patch.Content)
			if err != nil {
				return err
			}
			item = AgentAsset{Kind: kind, Name: name, Content: body, Version: 1}
			if err := r.models.ids.Insert(ctx, "oa_prompt", func(id int64) error {
				item.ID = id
				return r.models.ids.Insert(ctx, "oa_prompt_version", func(versionID int64) error {
					if _, err := tx.ExecContext(ctx, `INSERT INTO oa_prompt_version(id,prompt_id,version,content) VALUES(?,?,1,?)`, versionID, item.ID, body); err != nil {
						return err
					}
					_, err := tx.ExecContext(ctx, `INSERT INTO oa_prompt(id,kind,stage,name,current_version_id,content) VALUES(?,?, '',?,?,?)`, item.ID, kind, name, versionID, body)
					return err
				})
			}); err != nil {
				return err
			}
			item.UpdatedAt = time.Now()
			out.Asset = item
			out.Version = 1
			return recordConfigWrite(tx, audit, item.ID)
		}
		if err != nil {
			return err
		}
		item.Content = content.String
		item.UpdatedAt = updated.Time
		if !content.Valid {
			if expected == nil || *expected != out.Version {
				return ErrPromptConflict
			}
			if !patch.ContentPresent {
				return ErrPromptNotFound
			}
			body, err := normalizeAssetContent(patch.Content)
			if err != nil {
				return err
			}
			item.Content = body
		} else if expected == nil || *expected != out.Version {
			return ErrPromptConflict
		} else if patch.ContentPresent {
			body, err := normalizeAssetContent(patch.Content)
			if err != nil {
				return err
			}
			item.Content = body
		} else {
			item.Content = content.String
		}
		if patch.ContentPresent || !content.Valid {
			if err := checkSharedAssetLengthWithContent(ctx, tx, item.ID, item.Content); err != nil {
				return err
			}
		}
		if item.Content == "" {
			return ErrAssetInput
		}
		next := out.Version + 1
		var versionID int64
		if err := r.models.ids.Insert(ctx, "oa_prompt_version", func(id int64) error {
			versionID = id
			_, err := tx.ExecContext(ctx, `INSERT INTO oa_prompt_version(id,prompt_id,version,content) VALUES(?,?,?,?)`, id, item.ID, next, item.Content)
			return err
		}); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE oa_prompt SET content=?,current_version_id=? WHERE id=?`, item.Content, versionID, item.ID); err != nil {
			return err
		}
		item.UpdatedAt = time.Now()
		out.Version = next
		item.Version = next
		out.Asset = item
		return recordConfigWrite(tx, audit, item.ID)
	})
	return out, err
}

func (r *AgentRepository) DeleteAsset(ctx context.Context, id int64, kind string) error {
	return r.models.aiWrite(ctx, func(tx *sql.Tx) error {
		refs, err := assetRefCount(ctx, tx, id, kind)
		if err != nil {
			return err
		}
		if refs != 0 {
			return ErrAIReferenced
		}
		_, err = tx.ExecContext(ctx, `UPDATE oa_prompt SET content=NULL WHERE id=?`, id)
		return err
	})
}
func (r *AgentRepository) DeleteAssetByName(ctx context.Context, kind, name string, expected int) error {
	return r.DeleteAssetAudited(ctx, kind, name, expected, nil)
}

func (r *AgentRepository) DeleteAssetAudited(ctx context.Context, kind, name string, expected int, audit ConfigAudit) error {
	return r.models.aiWrite(ctx, func(tx *sql.Tx) error {
		var id int64
		var version int
		var content sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT p.id,COALESCE((SELECT MAX(hv.version) FROM oa_prompt_version hv WHERE hv.prompt_id=p.id),0),p.content FROM oa_prompt p WHERE p.kind=? AND p.name=? FOR UPDATE`, kind, strings.TrimSpace(name)).Scan(&id, &version, &content); errors.Is(err, sql.ErrNoRows) {
			return ErrPromptNotFound
		} else if err != nil {
			return err
		}
		if !content.Valid {
			return ErrPromptNotFound
		}
		if version != expected {
			return ErrPromptConflict
		}
		refs, err := assetRefCount(ctx, tx, id, kind)
		if err != nil {
			return err
		}
		if refs != 0 {
			return ErrAIReferenced
		}
		if _, err = tx.ExecContext(ctx, `UPDATE oa_prompt SET content=NULL,current_version_id=0 WHERE id=?`, id); err != nil {
			return err
		}
		return recordConfigWrite(tx, audit, id)
	})
}
