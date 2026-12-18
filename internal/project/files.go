package project

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"path"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/gfs"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

type Node struct {
	ID        int64     `json:"id,string"`
	ParentID  int64     `json:"parent_id,string"`
	Name      string    `json:"name"`
	Kind      string    `json:"kind"`
	Version   int       `json:"version"`
	UpdatedAt time.Time `json:"updated_at"`
	Text      *string   `json:"text,omitempty"`
	Image     []byte    `json:"image,omitempty"`
}

func lookup(nodes []Node, id int64) (Node, bool) {
	for _, n := range nodes {
		if n.ID == id {
			return n, true
		}
	}
	return Node{}, false
}

// Within uses the current tree, never a path supplied by a model.
func Within(nodes []Node, root, id int64) bool {
	for id > 0 {
		n, ok := lookup(nodes, id)
		if !ok {
			return false
		}
		if root == 0 || root == id {
			return true
		}
		id = n.ParentID
	}
	return false
}
func validParent(nodes []Node, id, parent int64) bool {
	if parent == 0 {
		return true
	}
	p, ok := lookup(nodes, parent)
	return ok && p.Kind == "dir" && (id == 0 || !Within(nodes, id, parent))
}
func (s *Store) Nodes(ctx context.Context, a Actor, pid int64, search string) ([]Node, error) {
	if pid <= 0 {
		return nil, ErrInput
	}
	if err := check(ctx, s.DB, a, pid, tenantperm.ProjectRead); err != nil {
		return nil, err
	}
	return listNodes(ctx, s.DB, pid, search)
}
func listNodes(ctx context.Context, q reader, pid int64, search string) ([]Node, error) {
	query := `SELECT id,parent_id,name,kind,version,updated_at FROM project_node WHERE project_id=?`
	args := []any{pid}
	if search != "" {
		query += " AND (LOCATE(?,name)>0 OR LOCATE(?,body)>0)"
		args = append(args, search, search)
	}
	rows, err := q.QueryContext(ctx, query+" ORDER BY name", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read only
	nodes := []Node{}
	for rows.Next() {
		var n Node
		if err = rows.Scan(&n.ID, &n.ParentID, &n.Name, &n.Kind, &n.Version, &n.UpdatedAt); err != nil {
			return nil, err
		}
		nodes = append(nodes, n)
	}
	return nodes, rows.Err()
}

const maxImage = 10 << 20

func (s *Store) Read(ctx context.Context, a Actor, pid, id int64) (Node, error) {
	var n Node
	if pid <= 0 || id <= 0 {
		return n, ErrInput
	}
	if err := check(ctx, s.DB, a, pid, tenantperm.ProjectRead); err != nil {
		return n, err
	}
	var file sql.NullInt64
	var origin sql.NullString
	err := s.DB.QueryRowContext(ctx, `SELECT id,parent_id,name,kind,version,updated_at,body,gfs_id,gfs_origin FROM project_node WHERE project_id=? AND id=?`, pid, id).Scan(&n.ID, &n.ParentID, &n.Name, &n.Kind, &n.Version, &n.UpdatedAt, &n.Text, &file, &origin)
	if errors.Is(err, sql.ErrNoRows) {
		return n, tenant.ErrNotFound
	}
	if err != nil || n.Kind != "image" {
		return n, err
	}
	client, err := s.GFS(ctx)
	if err != nil {
		return n, err
	}
	if origin.String != client.Origin() {
		return n, gfs.ErrObjectUnavailable
	}
	n.Image, err = client.ReadObject(ctx, file.Int64, maxImage)
	return n, err
}

func imageFormat(data []byte) string {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || (format != "png" && format != "jpeg") || cfg.Height <= 0 || cfg.Width > 40000000/cfg.Height {
		return ""
	}
	if _, _, err = image.Decode(bytes.NewReader(data)); err != nil {
		return ""
	}
	return format
}

func (n Node) validate() error {
	if !validName(n.Name) {
		return ErrInput
	}
	ext := strings.ToLower(path.Ext(n.Name))
	switch n.Kind {
	case "dir":
		if n.Text != nil || n.Image != nil {
			return ErrInput
		}
	case "text":
		if n.Image != nil || (ext != ".md" && ext != ".txt") || (n.Text != nil && len(*n.Text) > 1<<20) {
			return ErrInput
		}
	case "image":
		if n.Text != nil || (ext != ".jpg" && ext != ".jpeg" && ext != ".png") || len(n.Image) > maxImage || (n.ID == 0 && n.Image == nil) {
			return ErrInput
		}
		if n.Image != nil {
			format := imageFormat(n.Image)
			if format == "" || (format == "png") != (ext == ".png") {
				return ErrInput
			}
		}
	default:
		return ErrInput
	}
	return nil
}

// SaveNode replaces supplied content only. An omitted body means rename/move.
func (s *Store) SaveNode(ctx context.Context, a Actor, pid int64, n *Node) error {
	if pid <= 0 {
		return ErrInput
	}
	if err := check(ctx, s.DB, a, pid, tenantperm.ProjectEdit); err != nil {
		return err
	}
	if err := n.validate(); err != nil {
		return err
	}
	var file, origin any
	if n.Image != nil {
		client, e := s.GFS(ctx)
		if e != nil {
			return e
		}
		file, e = client.UploadObject(ctx, fmt.Sprintf("wxcp-projects/%d/{{uuid}}%s", pid, path.Ext(n.Name)), n.Name, n.Image)
		if e != nil {
			return e
		}
		origin = client.Origin()
	}
	if n.ID == 0 && n.Kind == "text" && n.Text == nil {
		n.Text = new(string)
	}
	return s.change(ctx, a, pid, func(tx *sql.Tx, nodes []Node) error {
		if !validParent(nodes, n.ID, n.ParentID) {
			return ErrInput
		}
		parents := []int64{n.ParentID}
		var err error
		if n.ID == 0 {
			err = s.IDs.Insert(ctx, "project_node", func(id int64) error {
				n.ID = id
				_, e := tx.ExecContext(ctx, `INSERT INTO project_node(id,project_id,parent_id,name,kind,body,gfs_id,gfs_origin,updated_at) VALUES(?,?,?,?,?,?,?,?,NOW(6))`, id, pid, n.ParentID, n.Name, n.Kind, n.Text, file, origin)
				return e
			})
			n.Version = 1
		} else {
			old, ok := lookup(nodes, n.ID)
			if !ok || old.Version != n.Version {
				return ErrConflict
			}
			parents = append(parents, old.ParentID)
			if old.Kind != n.Kind || n.Kind == "image" && file == nil && !strings.EqualFold(path.Ext(old.Name), path.Ext(n.Name)) {
				return ErrInput
			}
			_, err = tx.ExecContext(ctx, `UPDATE project_node SET name=?,parent_id=?,body=COALESCE(?,body),gfs_id=COALESCE(?,gfs_id),gfs_origin=COALESCE(?,gfs_origin),version=version+1,updated_at=NOW(6) WHERE id=? AND project_id=?`, n.Name, n.ParentID, n.Text, file, origin, n.ID, pid)
			n.Version++
			// A directory move changes the path shown when deleting or editing its descendants.
			if err == nil && n.Kind == "dir" && (old.Name != n.Name || old.ParentID != n.ParentID) {
				for _, child := range nodes {
					if child.ID != n.ID && Within(nodes, n.ID, child.ID) {
						if _, e := tx.ExecContext(ctx, "UPDATE project_node SET version=version+1 WHERE id=?", child.ID); e != nil {
							return e
						}
					}
				}
			}
		}
		if database.IsDuplicateKey(err, "uk_project_node") {
			return ErrConflict
		}
		if err != nil {
			return err
		}
		return touchParents(ctx, tx, nodes, parents...)
	})
}

func touchParents(ctx context.Context, tx *sql.Tx, nodes []Node, parents ...int64) error {
	seen := map[int64]bool{}
	for _, id := range parents {
		for id != 0 && !seen[id] {
			seen[id] = true
			if _, err := tx.ExecContext(ctx, "UPDATE project_node SET version=version+1,updated_at=NOW(6) WHERE id=?", id); err != nil {
				return err
			}
			n, _ := lookup(nodes, id)
			id = n.ParentID
		}
	}
	return nil
}

func (s *Store) DeleteNode(ctx context.Context, a Actor, pid, id int64, version int) error {
	return s.change(ctx, a, pid, func(tx *sql.Tx, nodes []Node) error {
		n, ok := lookup(nodes, id)
		if !ok || n.Version != version {
			return ErrConflict
		}
		for _, item := range nodes {
			if Within(nodes, id, item.ID) {
				if _, err := tx.ExecContext(ctx, "DELETE FROM project_node WHERE project_id=? AND id=?", pid, item.ID); err != nil {
					return err
				}
			}
		}
		return touchParents(ctx, tx, nodes, n.ParentID)
	})
}

func (s *Store) change(ctx context.Context, a Actor, pid int64, fn func(*sql.Tx, []Node) error) error {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // committed on success
	var id int64
	err = tx.QueryRowContext(ctx, "SELECT id FROM workspace_project WHERE tenant_id=? AND id=? FOR UPDATE", a.TenantID, pid).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return tenant.ErrNotFound
	}
	if err != nil {
		return err
	}
	if err = check(ctx, tx, a, pid, tenantperm.ProjectEdit); err != nil {
		return err
	}
	nodes, err := listNodes(ctx, tx, pid, "")
	if err != nil {
		return err
	}
	if err = fn(tx, nodes); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE workspace_project SET updated_at=NOW(6) WHERE id=?", pid); err != nil {
		return err
	}
	if s.AuditWrite != nil {
		if err = s.AuditWrite(ctx, tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}
