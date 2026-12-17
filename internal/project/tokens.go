package project

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

type Token struct {
	ID          int64      `json:"id,string"`
	Name        string     `json:"name"`
	Fingerprint string     `json:"fingerprint"`
	Write       bool       `json:"write"`
	All         bool       `json:"all"`
	ProjectIDs  []string   `json:"project_ids"`
	Version     int        `json:"version"`
	CreatedAt   time.Time  `json:"created_at"`
	RevokedAt   *time.Time `json:"revoked_at"`
}

func (t Token) Allows(id int64, write bool) bool {
	return (!write || t.Write) && (t.All || slices.Contains(t.ProjectIDs, strconv.FormatInt(id, 10)))
}

const tokenOwner = `member_id=(SELECT id FROM tenant_member WHERE tenant_id=? AND account_id=?)`

func (s *Store) Tokens(ctx context.Context, a Actor) ([]Token, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id,name,fingerprint,can_write,all_projects,project_ids,version,created_at,revoked_at FROM project_mcp_token WHERE `+tokenOwner+" ORDER BY created_at DESC", a.TenantID, a.UserID)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read only
	list := []Token{}
	for rows.Next() {
		var t Token
		var data []byte
		if err = rows.Scan(&t.ID, &t.Name, &t.Fingerprint, &t.Write, &t.All, &data, &t.Version, &t.CreatedAt, &t.RevokedAt); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(data, &t.ProjectIDs); err != nil {
			return nil, err
		}
		list = append(list, t)
	}
	return list, rows.Err()
}
func (s *Store) SaveToken(ctx context.Context, a Actor, t *Token) (string, error) {
	t.Name = strings.TrimSpace(t.Name)
	if t.Name == "" || utf8.RuneCountInString(t.Name) > 64 || !t.All && len(t.ProjectIDs) == 0 {
		return "", ErrInput
	}
	if t.All {
		t.ProjectIDs = []string{}
	}
	for _, id := range t.ProjectIDs {
		pid, e := strconv.ParseInt(id, 10, 64)
		if e != nil || pid < 1 {
			return "", ErrInput
		}
		if e = check(ctx, s.DB, a, pid, tenantperm.ProjectRead); e != nil {
			return "", e
		}
	}
	data, err := json.Marshal(t.ProjectIDs)
	if err != nil {
		return "", err
	}
	if t.ID != 0 {
		return "", changed(s.DB.ExecContext(ctx, `UPDATE project_mcp_token SET name=?,can_write=?,all_projects=?,project_ids=?,version=version+1 WHERE id=? AND version=? AND revoked_at IS NULL AND `+tokenOwner, t.Name, t.Write, t.All, data, t.ID, t.Version, a.TenantID, a.UserID))
	}
	var b [32]byte
	if _, err = rand.Read(b[:]); err != nil {
		return "", err
	}
	secret := "wxcp_project_" + base64.RawURLEncoding.EncodeToString(b[:])
	hash := sha256.Sum256([]byte(secret))
	err = s.IDs.Insert(ctx, "project_mcp_token", func(id int64) error {
		t.ID = id
		return changed(s.DB.ExecContext(ctx, `INSERT INTO project_mcp_token(id,member_id,name,digest,fingerprint,can_write,all_projects,project_ids,created_at)
 SELECT ?,m.id,?,?,?,?,?,?,NOW(6)`+actorSQL, id, t.Name, hash[:], hex.EncodeToString(hash[:4]), t.Write, t.All, data, a.TenantID, a.UserID))
	})
	if err != nil {
		return "", err
	}
	return secret, nil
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
	var i Identity
	if !strings.HasPrefix(secret, "wxcp_project_") {
		return i, tenant.ErrForbidden
	}
	hash := sha256.Sum256([]byte(secret))
	var data []byte
	err := s.DB.QueryRowContext(ctx, `SELECT m.tenant_id,m.account_id,a.phone,k.id,k.name,k.can_write,k.all_projects,k.project_ids FROM project_mcp_token k
 JOIN tenant_member m ON m.id=k.member_id JOIN account a ON a.id=m.account_id AND a.status=1 JOIN tenant t ON t.id=m.tenant_id AND t.status=1
 WHERE k.digest=? AND k.revoked_at IS NULL`, hash[:]).Scan(&i.TenantID, &i.UserID, &i.Phone, &i.ID, &i.Name, &i.Write, &i.All, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return i, tenant.ErrForbidden
	}
	if err != nil {
		return i, err
	}
	return i, json.Unmarshal(data, &i.ProjectIDs)
}
