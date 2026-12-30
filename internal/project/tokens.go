package project

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mcpgrant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

type Token struct {
	Grants      []string   `json:"grants"`
	AppIDs      []string   `json:"appids"`
	AllAppIDs   bool       `json:"all_appids"`
	ID          int64      `json:"id,string"`
	Name        string     `json:"name"`
	Fingerprint string     `json:"fingerprint"`
	All         bool       `json:"all"`
	ProjectIDs  []string   `json:"project_ids"`
	Version     int        `json:"version"`
	CreatedAt   time.Time  `json:"created_at"`
	RevokedAt   *time.Time `json:"revoked_at"`
}

func (t Token) Allows(id int64, write bool) bool {
	if !slices.Contains(t.Grants, "project.read") || write && !slices.Contains(t.Grants, "project.edit") && !slices.Contains(t.Grants, "project.delete") {
		return false
	}
	return t.All || slices.Contains(t.ProjectIDs, strconv.FormatInt(id, 10))
}

// AllowsAppID checks the token scope only. Membership is checked by the account query.
func (t Token) AllowsAppID(app string) bool {
	return app != "" && app != "*" && (t.AllAppIDs || slices.Contains(t.AppIDs, app))
}

const tokenOwner = `member_id=(SELECT id FROM tenant_member WHERE tenant_id=? AND account_id=?)`

// Use the same consistent snapshot for the token version and both grant sets.
func loadTokenGrants(ctx context.Context, tx *sql.Tx, tokens []Token) error {
	ids := make([]int64, len(tokens))
	for n := range tokens {
		ids[n] = tokens[n].ID
	}
	features, err := mcpgrant.Features(ctx, tx, mcpgrant.Personal, ids)
	if err != nil {
		return err
	}
	resources, err := mcpgrant.Resources(ctx, tx, ids)
	if err != nil {
		return err
	}
	for n := range tokens {
		t := &tokens[n]
		t.Grants = features[t.ID]
		t.AppIDs = []string{}
		t.ProjectIDs = []string{}
		for _, r := range resources[t.ID] {
			switch r.Type {
			case "project":
				if r.Key == "*" {
					t.All = true
				} else {
					t.ProjectIDs = append(t.ProjectIDs, r.Key)
				}
			case "authorizer":
				if r.Key == "*" {
					t.AllAppIDs = true
				} else {
					t.AppIDs = append(t.AppIDs, r.Key)
				}
			}
		}
	}
	return nil
}

func (s *Store) Tokens(ctx context.Context, a Actor) ([]Token, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck // Ends read-only snapshot.
	rows, err := tx.QueryContext(ctx, `SELECT id,name,fingerprint,version,created_at,revoked_at FROM project_mcp_token WHERE `+tokenOwner+" ORDER BY created_at DESC", a.TenantID, a.UserID)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // Read-only cursor.
	list := []Token{}
	for rows.Next() {
		var t Token
		if err = rows.Scan(&t.ID, &t.Name, &t.Fingerprint, &t.Version, &t.CreatedAt, &t.RevokedAt); err != nil {
			return nil, err
		}
		list = append(list, t)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if err = loadTokenGrants(ctx, tx, list); err != nil {
		return nil, err
	}
	return list, tx.Commit()
}

func (s *Store) SaveToken(ctx context.Context, a Actor, t *Token) (string, error) {
	t.Name = strings.TrimSpace(t.Name)
	if t.Name == "" || utf8.RuneCountInString(t.Name) > 64 || t.Grants == nil {
		return "", ErrInput
	}
	resources := make([]mcpgrant.Resource, 0, len(t.AppIDs)+len(t.ProjectIDs))
	if t.AllAppIDs {
		resources = append(resources, mcpgrant.Resource{Type: "authorizer", Key: "*"})
	} else {
		for _, app := range t.AppIDs {
			resources = append(resources, mcpgrant.Resource{Type: "authorizer", Key: app})
		}
	}
	if slices.Contains(t.Grants, "project.read") || slices.Contains(t.Grants, "analytics.project_filter") {
		if t.All {
			resources = append(resources, mcpgrant.Resource{Type: "project", Key: "*"})
		} else {
			if len(t.ProjectIDs) == 0 {
				return "", ErrInput
			}
			for _, id := range t.ProjectIDs {
				pid, e := strconv.ParseInt(id, 10, 64)
				if e != nil || pid < 1 || strconv.FormatInt(pid, 10) != id {
					return "", ErrInput
				}
				if e = check(ctx, s.DB, a, pid, tenantperm.ProjectRead); e != nil {
					return "", e
				}
				resources = append(resources, mcpgrant.Resource{Type: "project", Key: id})
			}
		}
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback() //nolint:errcheck // No-op after commit.
	tokenID := t.ID
	var secret string
	if tokenID != 0 {
		err = changed(tx.ExecContext(ctx, "UPDATE project_mcp_token SET name=?,version=version+1 WHERE id=? AND version=? AND revoked_at IS NULL AND "+tokenOwner, t.Name, tokenID, t.Version, a.TenantID, a.UserID))
	} else {
		var b [32]byte
		if _, err = rand.Read(b[:]); err != nil {
			return "", err
		}
		secret = "wxcp_project_" + base64.RawURLEncoding.EncodeToString(b[:])
		hash := sha256.Sum256([]byte(secret))
		err = s.IDs.Insert(ctx, "project_mcp_token", func(id int64) error {
			tokenID = id
			return changed(tx.ExecContext(ctx, `INSERT INTO project_mcp_token(id,member_id,name,digest,fingerprint,created_at)
 SELECT ?,m.id,?,?,?,NOW(6)`+actorSQL, id, t.Name, hash[:], hex.EncodeToString(hash[:4]), a.TenantID, a.UserID))
		})
	}
	if err != nil {
		return "", err
	}
	if err = mcpgrant.SaveFeatures(ctx, tx, s.IDs, mcpgrant.Personal, tokenID, t.Grants); err != nil {
		return "", err
	}
	if err = mcpgrant.SaveResources(ctx, tx, s.IDs, tokenID, resources); err != nil {
		return "", err
	}
	if err = tx.Commit(); err != nil {
		return "", err
	}
	t.ID = tokenID
	return secret, nil
}

type AnalyticsProject struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// AnalyticsProjects lists filter choices without loading files, members or account links.
func (s *Store) AnalyticsProjects(ctx context.Context, i Identity) ([]AnalyticsProject, error) {
	out := []AnalyticsProject{}
	if !slices.Contains(i.Grants, "analytics.project_filter") || !i.All && len(i.ProjectIDs) == 0 {
		return out, nil
	}
	query := "SELECT p.id,p.name FROM workspace_project p WHERE p.tenant_id=? AND EXISTS(SELECT 1" + actorSQL + allowedSQL + assignedSQL + ")"
	args := []any{i.TenantID, i.TenantID, i.UserID, tenantperm.ProjectRead}
	if !i.All {
		query += " AND p.id IN (?" + strings.Repeat(",?", len(i.ProjectIDs)-1) + ")"
		for _, id := range i.ProjectIDs {
			pid, err := strconv.ParseInt(id, 10, 64)
			if err != nil {
				return nil, ErrInput
			}
			args = append(args, pid)
		}
	}
	rows, err := s.DB.QueryContext(ctx, query+" ORDER BY p.name,p.id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // Read-only cursor.
	for rows.Next() {
		var p AnalyticsProject
		if err = rows.Scan(&p.ID, &p.Name); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func changed(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrConflict
	}
	return nil
}
func (s *Store) Revoke(ctx context.Context, a Actor, id int64) error {
	return changed(s.DB.ExecContext(ctx, "UPDATE project_mcp_token SET revoked_at=NOW(6),version=version+1 WHERE id=? AND revoked_at IS NULL AND "+tokenOwner, id, a.TenantID, a.UserID))
}

type Identity struct {
	Actor
	Token
	Phone string
}

func (s *Store) Authenticate(ctx context.Context, secret string) (Identity, error) {
	if !strings.HasPrefix(secret, "wxcp_project_") {
		return Identity{}, tenant.ErrForbidden
	}
	hash := sha256.Sum256([]byte(secret))
	return s.identity(ctx, "k.digest=?", hash[:])
}

func (s *Store) TokenIdentity(ctx context.Context, id int64) (Identity, error) {
	return s.identity(ctx, "k.id=?", id)
}

func (s *Store) identity(ctx context.Context, selector string, value any) (Identity, error) {
	var i Identity
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return i, err
	}
	defer tx.Rollback() //nolint:errcheck // Ends read-only snapshot.
	err = tx.QueryRowContext(ctx, `SELECT m.tenant_id,m.account_id,a.phone,k.id,k.name,k.version FROM project_mcp_token k
 JOIN tenant_member m ON m.id=k.member_id JOIN account a ON a.id=m.account_id AND a.status=1 JOIN tenant t ON t.id=m.tenant_id AND t.status=1
 WHERE `+selector+` AND k.revoked_at IS NULL`, value).Scan(&i.TenantID, &i.UserID, &i.Phone, &i.ID, &i.Name, &i.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return i, tenant.ErrForbidden
	}
	if err != nil {
		return i, err
	}
	tokens := []Token{i.Token}
	if err = loadTokenGrants(ctx, tx, tokens); err != nil {
		return i, err
	}
	i.Token = tokens[0]
	return i, tx.Commit()
}

// HasReadableProject checks registration without loading every project's files,
// account links or member assignments. The project store rechecks each operation.
func (s *Store) HasReadableProject(ctx context.Context, i Identity) (bool, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT p.id FROM workspace_project p WHERE p.tenant_id=? AND EXISTS(SELECT 1`+actorSQL+allowedSQL+assignedSQL+")", i.TenantID, i.TenantID, i.UserID, tenantperm.ProjectRead)
	if err != nil {
		return false, err
	}
	defer rows.Close() //nolint:errcheck // read only
	for rows.Next() {
		var pid int64
		if err = rows.Scan(&pid); err != nil {
			return false, err
		}
		if i.Allows(pid, false) {
			return true, nil
		}
	}
	return false, rows.Err()
}
