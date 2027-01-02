package mpdev

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

const (
	TemplateImportTimeout         = 30 * time.Second
	TemplateImportFinalizeTimeout = 5 * time.Second
)

var ErrTemplateImportConflict = errors.New("入库记录存在或状态已变化，请刷新后重试")
var ErrTemplateAddNotSent = errors.New("微信入库请求尚未发出")

type TemplateImport struct {
	ID              int64     `json:"import_id,string"`
	DraftID         int64     `json:"draft_id,string"`
	DraftCreatedAt  int64     `json:"-"`
	TemplateType    int       `json:"template_type"`
	ProjectID       int64     `json:"project_id,string"`
	Version         string    `json:"user_version"`
	SourceAppID     string    `json:"-"`
	Baseline        []int64   `json:"-"`
	WechatConfirmed bool      `json:"wechat_confirmed"`
	TemplateID      *int64    `json:"template_id,string"`
	CreatedAt       time.Time `json:"-"`
}

func (m TemplateImport) RetryAfter() time.Time {
	return m.CreatedAt.Add(TemplateImportTimeout + TemplateImportFinalizeTimeout)
}

// Candidates distinguishes a documented draft ID from absent metadata.
// A possible match without enough metadata for manual confirmation also blocks reposting.
func (m TemplateImport) Candidates(list []wxopen.Template) (exact, manual []wxopen.Template, possible bool) {
	for _, template := range list {
		if slices.Contains(m.Baseline, template.TemplateID) {
			continue
		}
		if template.DraftID != nil && *template.DraftID != m.DraftID {
			continue
		}
		if template.SourceMiniprogramAppID != "" && m.SourceAppID != "" && template.SourceMiniprogramAppID != m.SourceAppID {
			continue
		}
		if template.DraftID != nil {
			exact = append(exact, template)
			possible = true
		} else if template.UserVersion == "" || template.UserVersion == m.Version {
			possible = true
		}
		if m.SourceAppID != "" && template.SourceMiniprogramAppID == m.SourceAppID && template.UserVersion == m.Version {
			manual = append(manual, template)
		}
	}
	return exact, manual, possible
}

const importFields = `id,draft_id,draft_created_at,template_type,project_id,user_version,source_appid,baseline,wechat_confirmed,template_id,created_at`
const importSelect = `SELECT ` + importFields + ` FROM template_import`

type rowScanner interface {
	Scan(...any) error
}

func scanTemplateImport(row rowScanner) (TemplateImport, error) {
	var item TemplateImport
	var baseline []byte
	err := row.Scan(&item.ID, &item.DraftID, &item.DraftCreatedAt, &item.TemplateType, &item.ProjectID,
		&item.Version, &item.SourceAppID, &baseline, &item.WechatConfirmed, &item.TemplateID, &item.CreatedAt)
	if err != nil {
		return item, err
	}
	return item, json.Unmarshal(baseline, &item.Baseline)
}

func (r *TemplateProjectRepository) Import(ctx context.Context, id int64) (TemplateImport, error) {
	return scanTemplateImport(r.db.QueryRowContext(ctx, importSelect+" WHERE id=?", id))
}

func (r *TemplateProjectRepository) FindImport(ctx context.Context, draftID, createdAt int64, kind int) (TemplateImport, error) {
	return scanTemplateImport(r.db.QueryRowContext(ctx, importSelect+" WHERE draft_id=? AND draft_created_at=? AND template_type=?", draftID, createdAt, kind))
}

func (r *TemplateProjectRepository) PendingImports(ctx context.Context) ([]TemplateImport, error) {
	rows, err := r.db.QueryContext(ctx, importSelect+" WHERE template_id IS NULL ORDER BY id DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only cursor
	items := []TemplateImport{}
	for rows.Next() {
		item, err := scanTemplateImport(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (r *TemplateProjectRepository) BeginImport(ctx context.Context, item TemplateImport) (TemplateImport, bool, error) {
	baseline, err := json.Marshal(item.Baseline)
	if err != nil {
		return item, false, err
	}
	item.CreatedAt = time.Now()
	err = r.ids.Insert(ctx, "template_import", func(id int64) error {
		item.ID = id
		_, err := r.db.ExecContext(ctx, `INSERT INTO template_import
 (id,draft_id,draft_created_at,template_type,project_id,user_version,source_appid,baseline,created_at)
 VALUES (?,?,?,?,?,?,?,?,?)`, item.ID, item.DraftID, item.DraftCreatedAt, item.TemplateType, item.ProjectID,
			item.Version, item.SourceAppID, baseline, item.CreatedAt)
		return err
	})
	if database.IsDuplicateKey(err, "uk_template_import_draft") {
		existing, err := r.FindImport(ctx, item.DraftID, item.DraftCreatedAt, item.TemplateType)
		return existing, false, err
	}
	return item, err == nil, err
}

func (r *TemplateProjectRepository) ConfirmWechatImport(ctx context.Context, id int64) error {
	_, err := r.db.ExecContext(ctx, "UPDATE template_import SET wechat_confirmed=1 WHERE id=?", id)
	return err
}

func (r *TemplateProjectRepository) DiscardUnconfirmedImport(ctx context.Context, id int64) error {
	result, err := r.db.ExecContext(ctx, "DELETE FROM template_import WHERE id=? AND wechat_confirmed=0 AND template_id IS NULL", id)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return ErrTemplateImportConflict
	}
	return err
}

func (r *TemplateProjectRepository) BindImport(ctx context.Context, id, templateID int64, scope *DraftScope) (TemplateImport, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return TemplateImport{}, err
	}
	defer tx.Rollback() //nolint:errcheck // no effect after commit
	item, err := scanTemplateImport(tx.QueryRowContext(ctx, importSelect+" WHERE id=? FOR UPDATE", id))
	if err != nil || item.TemplateID != nil {
		return item, err
	}
	if scope != nil {
		// 与 saveScope 使用同一项目行锁，核对通过后再分配模板。
		var pid int64
		if err := tx.QueryRowContext(ctx, "SELECT id FROM template_project WHERE id=? FOR UPDATE", item.ProjectID).Scan(&pid); err != nil {
			return item, err
		}
		projects, err := readProjects(tx.QueryContext(ctx, projectSelect+" WHERE p.id=? ORDER BY t.id", pid))
		if err != nil {
			return item, err
		}
		current := projects[pid]
		if !scope.Matches(current, item.SourceAppID) || !slices.Contains(current.SourceAppIDs, item.SourceAppID) {
			return item, ErrTemplateImportConflict
		}
	}
	var existingProject int64
	assignment := "SELECT project_id FROM template_project_assignment WHERE template_id=? FOR UPDATE"
	err = tx.QueryRowContext(ctx, assignment, templateID).Scan(&existingProject)
	if errors.Is(err, sql.ErrNoRows) {
		existingProject = item.ProjectID
		err = r.ids.Insert(ctx, "template_project_assignment", func(pk int64) error {
			_, err := tx.ExecContext(ctx, "INSERT INTO template_project_assignment(id,template_id,project_id) VALUES (?,?,?)", pk, templateID, item.ProjectID)
			return err
		})
		if database.IsDuplicateKey(err, "uk_template_project_assignment_template") {
			err = tx.QueryRowContext(ctx, assignment, templateID).Scan(&existingProject)
		}
	}
	if err != nil {
		return item, err
	}
	_, err = tx.ExecContext(ctx, "UPDATE template_import SET template_id=?,wechat_confirmed=1 WHERE id=?", templateID, id)
	if err != nil {
		return item, err
	}
	if err := tx.Commit(); err != nil {
		return item, err
	}
	item.TemplateID = &templateID
	item.WechatConfirmed = true
	return item, nil
}

// CompleteAssignedImport reconciles an ordinary manual assignment with an
// outstanding import when the assigned template is its unique candidate.
func (r *TemplateProjectRepository) CompleteAssignedImport(ctx context.Context, list []wxopen.Template, templateID int64, kind int) error {
	items, err := r.PendingImports(ctx)
	if err != nil {
		return err
	}
	var importID int64
	for _, item := range items {
		if item.TemplateType != kind {
			continue
		}
		exact, manual, _ := item.Candidates(list)
		matched := exact
		if len(matched) == 0 {
			matched = manual
		}
		if len(matched) == 1 && matched[0].TemplateID == templateID {
			if importID != 0 {
				return nil
			}
			importID = item.ID
		}
	}
	if importID != 0 {
		_, err = r.BindImport(ctx, importID, templateID, nil)
	}
	return err
}
