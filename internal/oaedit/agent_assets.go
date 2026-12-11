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
		COALESCE(v.version,(SELECT MAX(version) FROM oa_prompt_version hv WHERE hv.prompt_id=p.id),0),v.created_at
		FROM oa_prompt p LEFT JOIN oa_prompt_version v ON v.id=p.current_version_id AND v.prompt_id=p.id
		WHERE p.kind=? AND p.content IS NOT NULL ORDER BY p.id`, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // Read-only cursor.
	items := []AgentAsset{}
	for rows.Next() {
		var item AgentAsset
		if err := rows.Scan(&item.ID, &item.Kind, &item.Name, &item.Content, &item.References, &item.Version, &item.UpdatedAt); err != nil {
			return nil, err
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
	item := AgentAsset{ID: id, Kind: kind, Name: strings.TrimSpace(name), Content: strings.TrimSpace(content)}
	if !validAssetKind(kind) || item.Name == "" || utf8.RuneCountInString(item.Name) > 40 || item.Content == "" || utf8.RuneCountInString(item.Content) > 4000 {
		return item, ErrAssetInput
	}
	err := r.models.aiWrite(ctx, func(tx *sql.Tx) error {
		if id == 0 {
			return r.models.ids.Insert(ctx, "oa_prompt", func(id int64) error {
				item.ID = id
				_, err := tx.ExecContext(ctx, `INSERT INTO oa_prompt (id,kind,name,content,current_version_id) VALUES (?,?,?,?,0)`, id, kind, item.Name, item.Content)
				return err
			})
		}
		refs, err := assetRefCount(ctx, tx, id, kind)
		if err != nil {
			return err
		}
		item.References = refs
		if _, err := tx.ExecContext(ctx, `UPDATE oa_prompt SET name=?,content=? WHERE id=?`, item.Name, item.Content, id); err != nil {
			return err
		}
		if refs == 0 {
			return nil
		}
		return checkSharedAssetLength(ctx, tx, id)
	})
	return item, err
}

func checkSharedAssetLength(ctx context.Context, tx *sql.Tx, id int64) error {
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
		if err := validateAgentLength(prompts, item.Role); err != nil {
			return err
		}
	}
	return nil
}

func (r *AgentRepository) UpsertAssetByName(ctx context.Context, kind string, patch AssetPatch, expected *int) (AssetUpsertResult, error) {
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
			COALESCE(v.version,(SELECT MAX(version) FROM oa_prompt_version hv WHERE hv.prompt_id=p.id),0),v.created_at
			FROM oa_prompt p LEFT JOIN oa_prompt_version v ON v.id=p.current_version_id AND v.prompt_id=p.id
			WHERE p.kind=? AND p.name=? FOR UPDATE`, kind, name).Scan(&item.ID, &item.Kind, &item.Name, &content, &item.References, &out.Version, &updated)
		if errors.Is(err, sql.ErrNoRows) {
			if expected != nil || !patch.ContentPresent {
				return ErrPromptConflict
			}
			body, err := normalizeAssetContent(patch.Content)
			if err != nil {
				return err
			}
			item = AgentAsset{Kind: kind, Name: name, Content: body, Version: 1}
			item.ID, err = r.models.ids.Next(ctx, "oa_prompt")
			if err != nil {
				return err
			}
			var versionID int64
			if err := r.models.ids.Insert(ctx, "oa_prompt_version", func(id int64) error {
				versionID = id
				_, err := tx.ExecContext(ctx, `INSERT INTO oa_prompt_version(id,prompt_id,version,content) VALUES(?,?,1,?)`, id, item.ID, body)
				return err
			}); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO oa_prompt(id,kind,stage,name,current_version_id,content) VALUES(?,?, '',?,?,?)`, item.ID, kind, name, versionID, body); err != nil {
				return err
			}
			item.UpdatedAt = time.Now()
			out.Asset = item
			return nil
		}
		if err != nil {
			return err
		}
		item.Content = content.String
		item.UpdatedAt = updated.Time
		if !content.Valid {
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
			if err := checkSharedAssetLength(ctx, tx, item.ID); err != nil {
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
		out.Asset = item
		return nil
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
	return r.models.aiWrite(ctx, func(tx *sql.Tx) error {
		var id int64
		var version int
		var content sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT p.id,COALESCE(v.version,(SELECT MAX(version) FROM oa_prompt_version hv WHERE hv.prompt_id=p.id),0),p.content FROM oa_prompt p LEFT JOIN oa_prompt_version v ON v.id=p.current_version_id AND v.prompt_id=p.id WHERE p.kind=? AND p.name=? FOR UPDATE`, kind, strings.TrimSpace(name)).Scan(&id, &version, &content); errors.Is(err, sql.ErrNoRows) {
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
		_, err := tx.ExecContext(ctx, `UPDATE oa_prompt SET content=NULL,current_version_id=0 WHERE id=?`, id)
		return err
	})
}
