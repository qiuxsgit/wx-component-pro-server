package oaedit

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"unicode/utf8"
)

var ErrAssetInput = errors.New("请填写配置名称和正文，正文最多 4000 字符")

type AgentAsset struct {
	ID         int64  `json:"id,string"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	Content    string `json:"content"`
	References int    `json:"references"`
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
		(SELECT COUNT(*) FROM oa_ai_agent a WHERE `+assetReferences+`)
		FROM oa_prompt p WHERE p.kind=? AND p.content IS NOT NULL ORDER BY p.id`, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // Read-only cursor.
	items := []AgentAsset{}
	for rows.Next() {
		var item AgentAsset
		if err := rows.Scan(&item.ID, &item.Kind, &item.Name, &item.Content, &item.References); err != nil {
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

func (r *AgentRepository) DeleteAsset(ctx context.Context, id int64, kind string) error {
	return r.models.aiWrite(ctx, func(tx *sql.Tx) error {
		refs, err := assetRefCount(ctx, tx, id, kind)
		if err != nil {
			return err
		}
		if refs != 0 {
			return ErrAIReferenced
		}
		// Keep the row so even the legacy seed statements cannot resurrect it.
		_, err = tx.ExecContext(ctx, `UPDATE oa_prompt SET content=NULL WHERE id=?`, id)
		return err
	})
}
