package oaedit

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/idgen"
)

var (
	ErrPromptNotFound = errors.New("提示词或版本不存在")
	ErrPromptConflict = errors.New("此配置已更新，请重新打开并核对当前版本")
	ErrPromptInvalid  = errors.New("请输入有效的规则名称及配置正文，正文最多 4000 字符")
	ErrPromptTooLong  = errors.New("此修改会使 Agent 提示词超过总长度限制，请精简后保存")
)

const promptLockID = -1

type PromptVersion struct {
	VersionID  int64     `json:"version_id,string"`
	Version    int       `json:"version"`
	Content    string    `json:"content"`
	OperatorID *int64    `json:"operator_id,string"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type Prompt struct {
	ID    int64  `json:"id,string"`
	Kind  string `json:"kind"`
	Stage string `json:"stage"`
	Name  string `json:"name"`
	PromptVersion
}

type PromptRepository struct {
	db  *sql.DB
	ids *idgen.Generator
}

func NewPromptRepository(db *sql.DB, ids *idgen.Generator) *PromptRepository {
	return &PromptRepository{db: db, ids: ids}
}

func (r *PromptRepository) List(ctx context.Context) ([]Prompt, error) {
	return listPrompts(ctx, r.db)
}

type promptQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func listPrompts(ctx context.Context, db promptQueryer) ([]Prompt, error) {
	rows, err := db.QueryContext(ctx, `SELECT p.id, p.kind, p.stage, p.name,
		latest.id AS version_id, latest.version, latest.content, latest.operator_id, latest.created_at
		FROM oa_prompt p
		JOIN oa_prompt_version latest ON latest.prompt_id=p.id AND latest.id=p.current_version_id
		WHERE p.kind IN ('persona','work','rule','skill') AND (p.id BETWEEN -7 AND -1 OR (p.kind='rule' AND p.id>0))
		UNION ALL SELECT id,kind,stage,name,0,0,content,NULL,NULL FROM oa_prompt WHERE kind IN ('common','output','scene','tool') AND content IS NOT NULL
		ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // Read-only query.
	items := make([]Prompt, 0)
	for rows.Next() {
		var p Prompt
		var operator sql.NullInt64
		var updated sql.NullTime
		var version sql.NullInt64
		var versionID sql.NullInt64
		var content sql.NullString
		if err := rows.Scan(&p.ID, &p.Kind, &p.Stage, &p.Name, &versionID, &version, &content, &operator, &updated); err != nil {
			return nil, err
		}
		if !content.Valid {
			continue
		}
		p.VersionID, p.Version, p.Content, p.UpdatedAt = versionID.Int64, int(version.Int64), content.String, updated.Time
		if operator.Valid {
			p.OperatorID = &operator.Int64
		}
		items = append(items, p)
	}
	return items, rows.Err()
}

func (r *PromptRepository) Snapshot(ctx context.Context) (PromptSnapshot, error) {
	items, err := r.List(ctx)
	if err != nil {
		return PromptSnapshot{}, err
	}
	return makePromptSnapshot(items)
}

func makePromptSnapshot(items []Prompt) (PromptSnapshot, error) {
	p := PromptSnapshot{Skills: map[string]string{}, Fragments: map[string]string{}}
	for _, item := range items {
		switch item.Kind {
		case "common", "output", "tool", "scene":
			p.Fragments[item.Name] = item.Content
		case "persona":
			p.Persona = item.Content
		case "work":
			p.Work = item.Content
		case "rule":
			p.Rules = append(p.Rules, item.Content)
		case "skill":
			p.Skills[item.Stage] = item.Content
		}
		p.Versions = append(p.Versions, PromptRef{PromptID: item.ID, VersionID: item.VersionID})
	}
	if p.Persona == "" || p.Work == "" {
		return PromptSnapshot{}, errors.New("公众号 Agent 缺少人设或工作内容")
	}
	for _, stage := range []string{"write", "format", "continue", "review"} {
		if err := validateAgentLength(p, stage); err != nil {
			return PromptSnapshot{}, err
		}
	}
	return p, nil
}

func (r *PromptRepository) Versions(ctx context.Context, id int64) ([]PromptVersion, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id, version, content, operator_id, created_at
		FROM oa_prompt_version WHERE prompt_id = ? ORDER BY version DESC`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // Read-only query.
	versions := make([]PromptVersion, 0)
	for rows.Next() {
		var v PromptVersion
		if err := rows.Scan(&v.VersionID, &v.Version, &v.Content, &v.OperatorID, &v.UpdatedAt); err != nil {
			return nil, err
		}
		versions = append(versions, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(versions) == 0 {
		return nil, ErrPromptNotFound
	}
	return versions, nil
}

func (r *PromptRepository) CreateRule(ctx context.Context, operator int64, name, content string) (Prompt, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 40 {
		return Prompt{}, ErrPromptInvalid
	}
	return r.write(ctx, Prompt{Kind: "rule", Name: name}, 0, operator, content, 0)
}

func (r *PromptRepository) Save(ctx context.Context, id int64, expected int, operator int64, content string) (Prompt, error) {
	return r.write(ctx, Prompt{ID: id}, expected, operator, content, 0)
}

func (r *PromptRepository) Restore(ctx context.Context, id int64, expected int, operator, versionID int64) (Prompt, error) {
	return r.write(ctx, Prompt{ID: id}, expected, operator, "", versionID)
}

func (r *PromptRepository) write(ctx context.Context, item Prompt, expected int, operator int64, content string, restoreID int64) (Prompt, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return Prompt{}, err
	}
	defer tx.Rollback() //nolint:errcheck // Commit ends the transaction.

	// All writes lock the persona row before the first consistent read, including rule creation.
	var locked int64
	if err := tx.QueryRowContext(ctx, "SELECT id FROM oa_prompt WHERE id = ? FOR UPDATE", promptLockID).Scan(&locked); err != nil {
		return Prompt{}, err
	}
	items, err := listPrompts(ctx, tx)
	if err != nil {
		return Prompt{}, err
	}

	creating := item.ID == 0
	index := len(items)
	if !creating {
		for i, current := range items {
			if current.ID == item.ID {
				index, item = i, current
				break
			}
		}
		if index == len(items) {
			return Prompt{}, ErrPromptNotFound
		}
		if item.Version != expected {
			return Prompt{}, ErrPromptConflict
		}
	}
	if restoreID != 0 {
		err := tx.QueryRowContext(ctx, "SELECT content FROM oa_prompt_version WHERE id = ? AND prompt_id = ?", restoreID, item.ID).Scan(&content)
		if errors.Is(err, sql.ErrNoRows) {
			return Prompt{}, ErrPromptNotFound
		}
		if err != nil {
			return Prompt{}, err
		}
	}
	content = strings.TrimSpace(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(content))
	if content == "" || utf8.RuneCountInString(content) > 4000 {
		return Prompt{}, ErrPromptInvalid
	}
	item.Content = content
	if creating {
		items = append(items, item)
	} else {
		items[index] = item
	}
	if _, err := makePromptSnapshot(items); err != nil {
		return Prompt{}, err
	}

	if creating {
		item.ID, err = r.ids.Next(ctx, "oa_prompt")
		if err != nil {
			return Prompt{}, err
		}
	}
	item.Version++
	item.OperatorID = &operator
	err = r.ids.Insert(ctx, "oa_prompt_version", func(versionID int64) error {
		item.VersionID = versionID
		_, err := tx.ExecContext(ctx, `INSERT INTO oa_prompt_version(id, prompt_id, version, content, operator_id)
			VALUES(?, ?, ?, ?, ?)`, versionID, item.ID, item.Version, item.Content, operator)
		return err
	})
	if err != nil {
		return Prompt{}, err
	}
	if creating {
		_, err = tx.ExecContext(ctx, "INSERT INTO oa_prompt(id, kind, name, current_version_id) VALUES(?, 'rule', ?, ?)", item.ID, item.Name, item.VersionID)
	} else {
		_, err = tx.ExecContext(ctx, "UPDATE oa_prompt SET current_version_id = ? WHERE id = ?", item.VersionID, item.ID)
	}
	if err != nil {
		return Prompt{}, err
	}
	if err := tx.QueryRowContext(ctx, "SELECT created_at FROM oa_prompt_version WHERE id = ?", item.VersionID).Scan(&item.UpdatedAt); err != nil {
		return Prompt{}, err
	}
	return item, tx.Commit()
}

// ReadFragments resolves fixed stage bindings for all existing and future Agents.
func ReadFragments(ctx context.Context, db promptQueryer, stage string) (map[string]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT name,content FROM oa_prompt
        WHERE kind IN ('common','output','tool','scene') AND content IS NOT NULL
        AND (stage=? OR (stage='all' AND ? IN ('chat','write','continue','format','review')) OR (stage='writing' AND ? IN ('write','continue')))`, stage, stage, stage)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // Read-only cursor.
	out := map[string]string{}
	for rows.Next() {
		var key, body string
		if err := rows.Scan(&key, &body); err != nil {
			return nil, err
		}
		out[key] = body
	}
	return out, rows.Err()
}
