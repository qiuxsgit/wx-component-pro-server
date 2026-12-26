package tenant

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

// Repository 只做 SQL。
type Repository struct {
	db  *sql.DB
	ids *idgen.Generator
}

// NewRepository 构造仓储。idgen 由上层共享注入。
func NewRepository(db *sql.DB, ids *idgen.Generator) *Repository {
	return &Repository{db: db, ids: ids}
}

// Create 建租户：tenant 行、owner 成员行、admin 与 user 的默认权限在同一事务里写入。
//
// 自助创建（SelfServiceQuota 非 nil）时，先对创建者的 account 行加 FOR UPDATE，
// 把「数一数已建几个 + 插入新的」串行化，并发请求不会一起越过额度。
func (r *Repository) Create(ctx context.Context, p CreateParams) (*Tenant, error) {
	name, err := NormalizeName(p.Name)
	if err != nil {
		return nil, err
	}
	requestedIdentifier, remark, err := normalizeMetadata(p.Identifier, p.Remark)
	if err != nil {
		return nil, err
	}

	adminKeys := tenantperm.Defaults(tenantperm.RoleAdmin)
	userKeys := tenantperm.Defaults(tenantperm.RoleUser)

	// 先取号再开事务：取号要走 Redis，不该占着数据库事务等网络。
	// 事务失败时这些号作废，主键本来就不要求连续。
	tenantID, err := r.ids.Next(ctx, "tenant")
	if err != nil {
		return nil, fmt.Errorf("tenant.Repository.Create 取号: %w", err)
	}
	memberID, err := r.ids.Next(ctx, "tenant_member")
	if err != nil {
		return nil, fmt.Errorf("tenant.Repository.Create 取号: %w", err)
	}
	permIDs, err := r.nextIDs(ctx, "tenant_role_permission", len(adminKeys)+len(userKeys))
	if err != nil {
		return nil, err
	}

	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, fmt.Errorf("tenant.Repository.Create 开事务: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // Commit 之后再 Rollback 只返回 ErrTxDone，无害

	var creator *int64
	if p.SelfServiceQuota != nil {
		creator = &p.OwnerAccountID
		if err := checkQuota(ctx, tx, p.OwnerAccountID, *p.SelfServiceQuota); err != nil {
			return nil, err
		}
	}

	now := time.Now()
	var identifier string
	for attempt := 0; ; attempt++ {
		identifier = requestedIdentifier
		if identifier == "" {
			identifier = "ws-" + strings.ToLower(rand.Text())
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO tenant
			(id, name, identifier, remark, owner_account_id, creator_account_id, status, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			tenantID, name, identifier, remark, p.OwnerAccountID, creator, StatusActive, now, now)
		if err == nil {
			break
		}
		if !database.IsDuplicateKey(err, "uk_tenant_identifier") || attempt == 3 {
			return nil, fmt.Errorf("tenant.Repository.Create 写 tenant: %w", err)
		}
		if requestedIdentifier != "" {
			return nil, ErrIdentifierTaken
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO tenant_member
		(id, tenant_id, account_id, role, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
		memberID, tenantID, p.OwnerAccountID, tenantperm.RoleOwner, now, now); err != nil {
		return nil, fmt.Errorf("tenant.Repository.Create 写 owner: %w", err)
	}
	if err := insertPermissions(ctx, tx, tenantID, tenantperm.RoleAdmin, adminKeys, permIDs[:len(adminKeys)], now); err != nil {
		return nil, err
	}
	if err := insertPermissions(ctx, tx, tenantID, tenantperm.RoleUser, userKeys, permIDs[len(adminKeys):], now); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("tenant.Repository.Create 提交: %w", err)
	}

	return &Tenant{
		ID: tenantID, Name: name, Identifier: identifier, Remark: remark, OwnerAccountID: p.OwnerAccountID, CreatorAccountID: creator,
		Status: StatusActive, CreatedAt: now, UpdatedAt: now,
	}, nil
}

func checkQuota(ctx context.Context, tx *sql.Tx, accountID int64, quota int) error {
	var locked int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM account WHERE id = ? FOR UPDATE`, accountID).Scan(&locked)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("tenant.Repository.Create: 创建者账号 %d 不存在", accountID)
	}
	if err != nil {
		return fmt.Errorf("tenant.Repository.Create 锁账号: %w", err)
	}

	var n int
	// 拿到账号行锁后读取最新提交的数量，普通读不锁住其他账号的索引间隙。
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM tenant WHERE creator_account_id = ? AND status <> ?`,
		accountID, StatusDeleted).Scan(&n); err != nil {
		return fmt.Errorf("tenant.Repository.Create 计数: %w", err)
	}
	if n >= quota {
		return ErrQuotaExceeded
	}
	return nil
}

func insertPermissions(ctx context.Context, tx *sql.Tx, tenantID int64, role tenantperm.Role,
	keys []tenantperm.Key, ids []int64, now time.Time) error {
	const q = `INSERT INTO tenant_role_permission
		(id, tenant_id, role, permission_key, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`
	for i, k := range keys {
		if _, err := tx.ExecContext(ctx, q, ids[i], tenantID, role, string(k), now, now); err != nil {
			return fmt.Errorf("tenant.Repository 写权限 %s/%s: %w", role, k, err)
		}
	}
	return nil
}

func (r *Repository) nextIDs(ctx context.Context, table string, n int) ([]int64, error) {
	out := make([]int64, n)
	for i := range out {
		id, err := r.ids.Next(ctx, table)
		if err != nil {
			return nil, fmt.Errorf("tenant.Repository 取号 %s: %w", table, err)
		}
		out[i] = id
	}
	return out, nil
}

const tenantColumns = `t.id, t.name, t.owner_account_id, t.creator_account_id, t.status, t.created_at, t.updated_at, COALESCE(t.identifier, ''), t.remark, t.developer_mode`

type rowScanner interface{ Scan(dest ...any) error }

func scanTenant(row rowScanner, extra ...any) (*Tenant, error) {
	var tn Tenant
	var creator sql.NullInt64
	dest := append([]any{&tn.ID, &tn.Name, &tn.OwnerAccountID, &creator, &tn.Status, &tn.CreatedAt, &tn.UpdatedAt, &tn.Identifier, &tn.Remark, &tn.DeveloperMode}, extra...)
	if err := row.Scan(dest...); err != nil {
		return nil, err
	}
	if creator.Valid {
		tn.CreatorAccountID = &creator.Int64
	}
	return &tn, nil
}

// Get 取租户。已注销的租户返回 ErrNotFound —— 注销后对一切读取都等同于不存在。
func (r *Repository) Get(ctx context.Context, id int64) (*Tenant, error) {
	q := `SELECT ` + tenantColumns + ` FROM tenant t WHERE t.id = ? AND t.status <> ?`
	tn, err := scanTenant(r.db.QueryRowContext(ctx, q, id, StatusDeleted))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrNotFound
	case err != nil:
		return nil, fmt.Errorf("tenant.Repository.Get: %w", err)
	}
	return tn, nil
}

// UpdateName 改租户名。调用方先 Get 确认租户存在（禁用 RowsAffected 判断不存在）。
func (r *Repository) UpdateName(ctx context.Context, id int64, name string) error {
	name, err := NormalizeName(name)
	if err != nil {
		return err
	}
	if _, err := r.db.ExecContext(ctx, `UPDATE tenant SET name = ?, updated_at = ? WHERE id = ?`,
		name, time.Now(), id); err != nil {
		return fmt.Errorf("tenant.Repository.UpdateName: %w", err)
	}
	return nil
}

func (r *Repository) SetDeveloperMode(ctx context.Context, id int64, enabled bool) error {
	return r.withLockedTenant(ctx, id, func(tx *sql.Tx, tn *Tenant) error {
		_, err := tx.ExecContext(ctx, "UPDATE tenant SET developer_mode = ?, updated_at = ? WHERE id = ?", enabled, time.Now(), tn.ID)
		return err
	})
}

// SetStatus 锁住未注销的租户，避免并发注销后仍向运营端报告更新成功。
func (r *Repository) SetStatus(ctx context.Context, id int64, status Status) error {
	return r.withLockedTenant(ctx, id, func(tx *sql.Tx, tn *Tenant) error {
		_, err := tx.ExecContext(ctx, "UPDATE tenant SET status = ?, updated_at = ? WHERE id = ?", status, time.Now(), tn.ID)
		return err
	})
}

// GetMember 取成员；不是成员返回 ErrNotMember。不检查租户状态，那是判定链的事。
func (r *Repository) GetMember(ctx context.Context, tenantID, accountID int64) (*Member, error) {
	const q = `SELECT m.tenant_id, m.account_id, a.phone, m.role, m.created_at
		FROM tenant_member m JOIN account a ON a.id = m.account_id
		WHERE m.tenant_id = ? AND m.account_id = ?`
	var m Member
	err := r.db.QueryRowContext(ctx, q, tenantID, accountID).
		Scan(&m.TenantID, &m.AccountID, &m.Phone, &m.Role, &m.CreatedAt)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrNotMember
	case err != nil:
		return nil, fmt.Errorf("tenant.Repository.GetMember: %w", err)
	}
	return &m, nil
}

// ListMembers 列出租户成员：owner 在前，其余按角色、加入时间排列。
func (r *Repository) ListMembers(ctx context.Context, tenantID int64) ([]Member, error) {
	const q = `SELECT m.tenant_id, m.account_id, a.phone, m.role, m.created_at
		FROM tenant_member m JOIN account a ON a.id = m.account_id
		WHERE m.tenant_id = ? ORDER BY m.role, m.created_at`
	rows, err := r.db.QueryContext(ctx, q, tenantID)
	if err != nil {
		return nil, fmt.Errorf("tenant.Repository.ListMembers: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor

	var out []Member
	for rows.Next() {
		var m Member
		if err := rows.Scan(&m.TenantID, &m.AccountID, &m.Phone, &m.Role, &m.CreatedAt); err != nil {
			return nil, fmt.Errorf("tenant.Repository.ListMembers scan: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("tenant.Repository.ListMembers rows: %w", err)
	}
	return out, nil
}

// ListMemberships 列出账号加入的未注销租户，按加入时间排列。停用的租户也列出，由前端显示状态。
func (r *Repository) ListMemberships(ctx context.Context, accountID int64) ([]Membership, error) {
	q := `SELECT ` + tenantColumns + `, m.role
		FROM tenant_member m JOIN tenant t ON t.id = m.tenant_id
		WHERE m.account_id = ? AND t.status <> ? ORDER BY m.created_at`
	rows, err := r.db.QueryContext(ctx, q, accountID, StatusDeleted)
	if err != nil {
		return nil, fmt.Errorf("tenant.Repository.ListMemberships: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor

	var out []Membership
	for rows.Next() {
		var role tenantperm.Role
		tn, err := scanTenant(rows, &role)
		if err != nil {
			return nil, fmt.Errorf("tenant.Repository.ListMemberships scan: %w", err)
		}
		out = append(out, Membership{Tenant: *tn, Role: role})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("tenant.Repository.ListMemberships rows: %w", err)
	}
	return out, nil
}

// RolePermissions 返回角色当前拥有的权限点，按 tenantperm 清单顺序。
//
// 库里有、代码清单里已经没有的 key 会被跳过：权限点从代码里删掉，
// 就不再授予任何东西，残留行不该再冒出来。
func (r *Repository) RolePermissions(ctx context.Context, tenantID int64, role tenantperm.Role) ([]tenantperm.Key, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT permission_key FROM tenant_role_permission WHERE tenant_id = ? AND role = ?`, tenantID, role)
	if err != nil {
		return nil, fmt.Errorf("tenant.Repository.RolePermissions: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor

	have := map[tenantperm.Key]bool{}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, fmt.Errorf("tenant.Repository.RolePermissions scan: %w", err)
		}
		have[tenantperm.Key(k)] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("tenant.Repository.RolePermissions rows: %w", err)
	}

	var out []tenantperm.Key
	for _, p := range tenantperm.Catalog() {
		if have[p.Key] {
			out = append(out, p.Key)
		}
	}
	return out, nil
}

// HasPermission 报告角色是否拥有某个权限点。owner 恒拥有全部，不查库。
func (r *Repository) HasPermission(ctx context.Context, tenantID int64, role tenantperm.Role, key tenantperm.Key) (bool, error) {
	if _, ok := tenantperm.Lookup(key); !ok {
		return false, nil
	}
	if role == tenantperm.RoleOwner {
		return true, nil
	}
	var one int
	err := r.db.QueryRowContext(ctx, `SELECT 1 FROM tenant_role_permission
		WHERE tenant_id = ? AND role = ? AND permission_key = ?`, tenantID, role, string(key)).Scan(&one)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("tenant.Repository.HasPermission: %w", err)
	}
	return true, nil
}

// ReplaceRolePermissions 在一个事务里把角色的权限整组换成 keys。
//
// keys 必须是调用方用 tenantperm.Normalize 校验过的结果。
func (r *Repository) ReplaceRolePermissions(ctx context.Context, tenantID int64, role tenantperm.Role, keys []tenantperm.Key) error {
	return r.replaceRolePermissions(ctx, tenantID, nil, role, keys)
}

// ReplaceRolePermissionsAsOwner 在替换权限的同一事务内复核 owner，避免转让前到达的请求覆盖新 owner 的设置。
func (r *Repository) ReplaceRolePermissionsAsOwner(ctx context.Context, tenantID, ownerID int64, role tenantperm.Role, keys []tenantperm.Key) error {
	return r.replaceRolePermissions(ctx, tenantID, &ownerID, role, keys)
}

func (r *Repository) replaceRolePermissions(ctx context.Context, tenantID int64, ownerID *int64, role tenantperm.Role, keys []tenantperm.Key) error {
	if !role.Configurable() {
		return fmt.Errorf("%w: %s", tenantperm.ErrRoleNotConfigurable, role)
	}
	ids, err := r.nextIDs(ctx, "tenant_role_permission", len(keys))
	if err != nil {
		return err
	}

	return r.withLockedTenant(ctx, tenantID, func(tx *sql.Tx, tn *Tenant) error {
		if ownerID != nil && tn.OwnerAccountID != *ownerID {
			return ErrForbidden
		}
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM tenant_role_permission WHERE tenant_id = ? AND role = ?`, tenantID, role); err != nil {
			return fmt.Errorf("tenant.Repository.ReplaceRolePermissions 删旧: %w", err)
		}
		return insertPermissions(ctx, tx, tenantID, role, keys, ids, time.Now())
	})
}
