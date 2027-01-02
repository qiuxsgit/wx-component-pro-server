package mpdev

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
)

const (
	TemplateCommon  = 1
	TemplatePrivate = 2
)

var (
	ErrInvalidVisibility     = errors.New("模板可见性须为 1 或 2")
	ErrInvalidTemplateTenant = errors.New("分配的租户不存在或已注销")
	ErrInvalidProjectName    = errors.New("项目名称须为 1 至 40 字")
	ErrInvalidSourceAppID    = errors.New("开发 AppID 须为 1 至 64 个可见 ASCII 字符")
	ErrProjectNameTaken      = errors.New("已有同名项目")
)

type TemplatePolicy struct {
	Visibility int
	TenantIDs  []int64
}

func (p TemplatePolicy) VisibleTo(tid int64) bool {
	return p.Visibility == TemplateCommon || (p.Visibility == TemplatePrivate && slices.Contains(p.TenantIDs, tid))
}

type ProjectTenant struct {
	ID   int64  `json:"tenant_id,string"`
	Name string `json:"name"`
}

type TemplateProject struct {
	ID            int64           `json:"project_id,string"`
	Name          string          `json:"name"`
	Visibility    int             `json:"visibility"`
	Tenants       []ProjectTenant `json:"tenants"`
	SourceAppIDs  []string        `json:"source_appids"`
	TemplateCount int             `json:"template_count"`
}

func (p TemplateProject) VisibleTo(tid int64) bool {
	return p.Visibility == TemplateCommon || (p.Visibility == TemplatePrivate && slices.ContainsFunc(p.Tenants, func(t ProjectTenant) bool { return t.ID == tid }))
}

type TemplateProjectRepository struct {
	db  *sql.DB
	ids *idgen.Generator
}

func NewTemplateProjectRepository(db *sql.DB, ids *idgen.Generator) *TemplateProjectRepository {
	return &TemplateProjectRepository{db: db, ids: ids}
}

const projectFields = `p.id,p.name,p.visibility,(SELECT COUNT(*) FROM template_project_assignment a WHERE a.project_id=p.id),t.id,t.name,
 COALESCE((SELECT JSON_ARRAYAGG(s.source_appid) FROM template_project_source s WHERE s.project_id=p.id),JSON_ARRAY())`
const projectSelect = `SELECT p.id,` + projectFields + ` FROM template_project p` + projectTenants
const projectTenants = ` LEFT JOIN template_project_tenant pt ON pt.project_id=p.id LEFT JOIN tenant t ON t.id=pt.tenant_id`

func (r *TemplateProjectRepository) List(ctx context.Context) ([]TemplateProject, error) {
	projects, err := r.projects(ctx, "")
	if err != nil {
		return nil, err
	}
	items := make([]TemplateProject, 0, len(projects))
	for _, project := range projects {
		items = append(items, project)
	}
	slices.SortFunc(items, func(a, b TemplateProject) int { return strings.Compare(a.Name, b.Name) })
	return items, nil
}

func (r *TemplateProjectRepository) Project(ctx context.Context, id int64) (TemplateProject, error) {
	projects, err := r.projects(ctx, " WHERE p.id=?", id)
	if err != nil {
		return TemplateProject{}, err
	}
	project, ok := projects[id]
	if !ok {
		return TemplateProject{}, sql.ErrNoRows
	}
	return project, nil
}

func (r *TemplateProjectRepository) projects(ctx context.Context, where string, args ...any) (map[int64]TemplateProject, error) {
	return readProjects(r.db.QueryContext(ctx, projectSelect+where+` ORDER BY t.id`, args...))
}

func (r *TemplateProjectRepository) TemplateProjects(ctx context.Context, ids []int64) (map[int64]TemplateProject, error) {
	if len(ids) == 0 {
		return map[int64]TemplateProject{}, nil
	}
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	return readProjects(r.db.QueryContext(ctx, `SELECT a.template_id,`+projectFields+` FROM template_project_assignment a
 JOIN template_project p ON p.id=a.project_id`+projectTenants+` WHERE a.template_id IN (`+placeholders+`) ORDER BY t.id`, args...))
}

func readProjects(rows *sql.Rows, err error) (map[int64]TemplateProject, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only cursor
	projects := make(map[int64]TemplateProject)
	for rows.Next() {
		var key int64
		var project TemplateProject
		var tenantID sql.NullInt64
		var name sql.NullString
		var sources []byte
		if err := rows.Scan(&key, &project.ID, &project.Name, &project.Visibility, &project.TemplateCount, &tenantID, &name, &sources); err != nil {
			return nil, err
		}
		project.SourceAppIDs = projects[key].SourceAppIDs
		project.Tenants = projects[key].Tenants
		if project.Tenants == nil {
			project.Tenants = []ProjectTenant{}
			if err := json.Unmarshal(sources, &project.SourceAppIDs); err != nil {
				return nil, err
			}
			slices.Sort(project.SourceAppIDs)
		}
		if tenantID.Valid {
			project.Tenants = append(project.Tenants, ProjectTenant{ID: tenantID.Int64, Name: name.String})
		}
		projects[key] = project
	}
	return projects, rows.Err()
}

func (r *TemplateProjectRepository) Policies(ctx context.Context, ids []int64) (map[int64]TemplatePolicy, error) {
	projects, err := r.TemplateProjects(ctx, ids)
	if err != nil {
		return nil, err
	}
	policies := make(map[int64]TemplatePolicy, len(projects))
	for id, project := range projects {
		tenantIDs := make([]int64, 0, len(project.Tenants))
		for _, member := range project.Tenants {
			tenantIDs = append(tenantIDs, member.ID)
		}
		policies[id] = TemplatePolicy{Visibility: project.Visibility, TenantIDs: tenantIDs}
	}
	return policies, nil
}

func (r *TemplateProjectRepository) Create(ctx context.Context, name string, visibility int, tenantIDs []int64, sourceAppIDs []string) (TemplateProject, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 40 {
		return TemplateProject{}, ErrInvalidProjectName
	}
	return r.saveScope(ctx, 0, name, visibility, tenantIDs, sourceAppIDs)
}

func (r *TemplateProjectRepository) SaveScope(ctx context.Context, id int64, visibility int, tenantIDs []int64, sourceAppIDs []string) (TemplateProject, error) {
	return r.saveScope(ctx, id, "", visibility, tenantIDs, sourceAppIDs)
}

func (r *TemplateProjectRepository) saveScope(ctx context.Context, id int64, name string, visibility int, tenantIDs []int64, sourceAppIDs []string) (TemplateProject, error) {
	switch visibility {
	case TemplateCommon:
		tenantIDs = nil
	case TemplatePrivate:
		tenantIDs = slices.Clone(tenantIDs)
		slices.Sort(tenantIDs)
		tenantIDs = slices.Compact(tenantIDs)
	default:
		return TemplateProject{}, ErrInvalidVisibility
	}
	sources := make([]string, 0, len(sourceAppIDs))
	for _, raw := range sourceAppIDs {
		appid := strings.TrimSpace(raw)
		if appid == "" {
			continue
		}
		if len(appid) > 64 || strings.IndexFunc(appid, func(r rune) bool { return r < '!' || r > '~' }) >= 0 {
			return TemplateProject{}, ErrInvalidSourceAppID
		}
		sources = append(sources, appid)
	}
	slices.Sort(sources)
	sources = slices.Compact(sources)
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return TemplateProject{}, err
	}
	defer tx.Rollback() //nolint:errcheck // no effect after commit
	// Tenant deletion also locks the tenant before removing its assignments.
	for _, tid := range tenantIDs {
		var status tenant.Status
		err := tx.QueryRowContext(ctx, "SELECT status FROM tenant WHERE id=? FOR SHARE", tid).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) || status == tenant.StatusDeleted {
			return TemplateProject{}, ErrInvalidTemplateTenant
		}
		if err != nil {
			return TemplateProject{}, err
		}
	}
	now := time.Now()
	if id == 0 {
		err = r.ids.Insert(ctx, "template_project", func(pk int64) error {
			id = pk
			_, err := tx.ExecContext(ctx, `INSERT INTO template_project(id,name,visibility,created_at,updated_at) VALUES (?,?,?,?,?)`, id, name, visibility, now, now)
			return err
		})
		if database.IsDuplicateKey(err, "uk_template_project_name") {
			err = ErrProjectNameTaken
		}
	} else {
		var found int64
		err = tx.QueryRowContext(ctx, "SELECT id FROM template_project WHERE id=? FOR UPDATE", id).Scan(&found)
		if err == nil {
			_, err = tx.ExecContext(ctx, "UPDATE template_project SET visibility=?,updated_at=? WHERE id=?", visibility, now, id)
		}
	}
	if err != nil {
		return TemplateProject{}, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM template_project_tenant WHERE project_id=?", id); err != nil {
		return TemplateProject{}, err
	}
	for _, tid := range tenantIDs {
		if err := r.ids.Insert(ctx, "template_project_tenant", func(pk int64) error {
			_, err := tx.ExecContext(ctx, "INSERT INTO template_project_tenant(id,project_id,tenant_id) VALUES (?,?,?)", pk, id, tid)
			return err
		}); err != nil {
			return TemplateProject{}, err
		}
	}
	// 旧客户端省略来源时保留关联，显式空数组则清空。
	if sourceAppIDs != nil {
		if _, err := tx.ExecContext(ctx, "DELETE FROM template_project_source WHERE project_id=?", id); err != nil {
			return TemplateProject{}, err
		}
		for _, appid := range sources {
			if err := r.ids.Insert(ctx, "template_project_source", func(pk int64) error {
				_, err := tx.ExecContext(ctx, "INSERT INTO template_project_source(id,project_id,source_appid) VALUES (?,?,?)", pk, id, appid)
				return err
			}); err != nil {
				return TemplateProject{}, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return TemplateProject{}, err
	}
	return r.Project(ctx, id)
}

func (r *TemplateProjectRepository) Assign(ctx context.Context, templateID, projectID int64) error {
	if _, err := r.Project(ctx, projectID); err != nil {
		return err
	}
	err := r.ids.Insert(ctx, "template_project_assignment", func(id int64) error {
		_, err := r.db.ExecContext(ctx, "INSERT INTO template_project_assignment(id,template_id,project_id) VALUES (?,?,?)", id, templateID, projectID)
		return err
	})
	if !database.IsDuplicateKey(err, "uk_template_project_assignment_template") {
		return err
	}
	_, err = r.db.ExecContext(ctx, "UPDATE template_project_assignment SET project_id=? WHERE template_id=?", projectID, templateID)
	return err
}

func (r *TemplateProjectRepository) DeleteAssignment(ctx context.Context, templateID int64) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no effect after commit
	if _, err := tx.ExecContext(ctx, "DELETE FROM template_import WHERE template_id=?", templateID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM template_project_assignment WHERE template_id=?", templateID); err != nil {
		return err
	}
	return tx.Commit()
}

// DraftScope 留在确认请求内部，工作台预览不返回其他工作空间的标识。
type DraftScope struct {
	ProjectID    int64
	Source, Name string
	Visibility   int
	TenantIDs    []int64
}

func NewDraftScope(p TemplateProject, source string) *DraftScope {
	s := &DraftScope{ProjectID: p.ID, Source: source, Name: p.Name, Visibility: p.Visibility}
	for _, t := range p.Tenants {
		s.TenantIDs = append(s.TenantIDs, t.ID)
	}
	slices.Sort(s.TenantIDs)
	return s
}

func (s *DraftScope) Matches(p TemplateProject, source string) bool {
	return p.ID == s.ProjectID && p.Name == s.Name && source == s.Source && p.Visibility == s.Visibility && slices.Equal(s.TenantIDs, NewDraftScope(p, source).TenantIDs)
}
