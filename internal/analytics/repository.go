package analytics

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
)

type Repository struct {
	DB  *sql.DB
	IDs *idgen.Generator
}

const active = `a.auth_status=1 AND a.tenant_bound_at IS NOT NULL AND (a.unauthorized_at IS NULL OR a.unauthorized_at<=a.tenant_bound_at) AND t.status=1`

func (r *Repository) Accounts(ctx context.Context, f Filter) ([]Account, error) {
	if f.ProjectID != 0 {
		var ok bool
		err := r.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM workspace_project p JOIN tenant_member m ON m.tenant_id=p.tenant_id
   WHERE p.tenant_id=? AND p.id=? AND m.account_id=? AND (m.role=1 OR EXISTS (SELECT 1 FROM project_member pm WHERE pm.member_id=m.id AND pm.project_id=p.id)))`, f.TenantID, f.ProjectID, f.UserID).Scan(&ok)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, tenant.ErrForbidden
		}
	}
	q := `SELECT a.tenant_id,a.appid,a.nick_name,a.account_type,a.tenant_bound_at,a.authorized_at,a.func_ids,
 COALESCE(JSON_UNQUOTE(JSON_EXTRACT(a.raw_info,'$.verify_type_info.id'))='0',0)
 FROM authorizer a JOIN tenant t ON t.id=a.tenant_id WHERE ` + active + ` AND a.account_type IN(1,2)`
	var args []any
	if f.TenantID != 0 {
		q += " AND a.tenant_id=?"
		args = append(args, f.TenantID)
	}
	if f.Assigned {
		q += ` AND EXISTS(SELECT 1 FROM member_authorizer ma WHERE ma.tenant_id=a.tenant_id AND ma.authorizer_appid=a.appid AND ma.account_id=?)`
		args = append(args, f.UserID)
	}
	if f.ProjectID != 0 {
		q += ` AND EXISTS(SELECT 1 FROM project_authorizer pa WHERE pa.project_id=? AND pa.appid=a.appid)`
		args = append(args, f.ProjectID)
	}
	if f.AppID != "" {
		q += " AND BINARY a.appid=?"
		args = append(args, f.AppID)
	}
	rows, err := r.DB.QueryContext(ctx, q+" ORDER BY a.appid", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read only
	var out []Account
	for rows.Next() {
		var a Account
		var bound time.Time
		var auth sql.NullTime
		var ids []byte
		if err := rows.Scan(&a.TenantID, &a.AppID, &a.Name, &a.Type, &bound, &auth, &ids, &a.Verified); err != nil {
			return nil, err
		}
		a.Binding = strconv.FormatInt(bound.UnixMicro(), 10)
		a.Authorized = auth.Time
		if len(ids) > 0 {
			if err := json.Unmarshal(ids, &a.FuncIDs); err != nil {
				return nil, err
			}
		}
		if a.Name == "" {
			a.Name = a.AppID
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if f.AppID != "" && len(out) == 0 {
		return nil, tenant.ErrNotFound
	}
	return out, nil
}

func (r *Repository) Read(ctx context.Context, accounts []Account, kinds []string, begin, end string) error {
	return r.read(ctx, accounts, kinds, begin, end, false)
}

func (r *Repository) ReadStatus(ctx context.Context, accounts []Account, kinds []string, begin, end string) error {
	return r.read(ctx, accounts, kinds, begin, end, true)
}

func (r *Repository) read(ctx context.Context, accounts []Account, kinds []string, begin, end string, status bool) error {
	if len(accounts) == 0 || len(kinds) == 0 {
		return nil
	}
	args := []any{accounts[0].TenantID, begin, end}
	for _, k := range kinds {
		args = append(args, k)
	}
	byID := make(map[string]*Account, len(accounts))
	for i := range accounts {
		a := &accounts[i]
		args = append(args, a.AppID, a.Binding)
		byID[a.AppID] = a
	}
	payload := "payload"
	if status {
		// 覆盖率只需要核心指标和来源，不读取广告位、广告单元等明细。
		payload = "IF(kind='sources',payload,JSON_REMOVE(payload,'$.groups'))"
	}
	q := `SELECT appid,kind,stat_date,` + payload + `,state,message,last_success_at,updated_at FROM workspace_analytics_day
 WHERE tenant_id=? AND stat_date BETWEEN ? AND ? AND kind IN (?` + strings.Repeat(",?", len(kinds)-1) + `) AND (appid,ownership) IN ((?,?)` + strings.Repeat(",(?,?)", len(accounts)-1) + ")"
	rows, err := r.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	defer rows.Close() //nolint:errcheck // read only
	for rows.Next() {
		var id, k, state, msg string
		var date time.Time
		var updated sql.NullTime
		var attempted time.Time
		var data []byte
		if err := rows.Scan(&id, &k, &date, &data, &state, &msg, &updated, &attempted); err != nil {
			return err
		}
		a := byID[id]
		if a == nil || !a.permits(k) {
			continue
		}
		var d Day
		if len(data) > 0 {
			if err := json.Unmarshal(data, &d); err != nil {
				return fmt.Errorf("analytics payload: %w", err)
			}
		}
		d.Date = date.Format(time.DateOnly)
		d.Kind = k
		d.Attempt = state
		d.Message = msg
		d.Updated = updated.Time
		d.AttemptedAt = attempted
		if len(data) == 0 || state == "blocked" {
			d.State = state
		}
		if d.State == "ok" && state != "ok" && msg == "" {
			d.Message = "微信暂未返回新数据，显示上次成功结果"
		}
		a.Days = append(a.Days, d)
	}
	return rows.Err()
}

func (r *Repository) Save(ctx context.Context, a Account, d Day) error {
	var payload []byte
	if d.State == "ok" {
		data, err := json.Marshal(d)
		if err != nil {
			return err
		}
		payload = data
	}
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit
	var binding time.Time
	err = tx.QueryRowContext(ctx, `SELECT a.tenant_bound_at FROM authorizer a JOIN tenant t ON t.id=a.tenant_id
 WHERE a.tenant_id=? AND BINARY a.appid=? AND a.authorized_at<=>? AND `+active+` FOR SHARE`, a.TenantID, a.AppID, sql.NullTime{Time: a.Authorized, Valid: !a.Authorized.IsZero()}).Scan(&binding)
	if err == sql.ErrNoRows || err == nil && a.Binding != strconv.FormatInt(binding.UnixMicro(), 10) {
		return tenant.ErrNotFound
	}
	if err != nil {
		return err
	}
	key := []any{a.TenantID, a.AppID, a.Binding, d.Kind, d.Date}
	var id int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM workspace_analytics_day WHERE tenant_id=? AND appid=? AND ownership=? AND kind=? AND stat_date=? FOR UPDATE`, key...).Scan(&id)
	switch err {
	case sql.ErrNoRows:
		err = r.IDs.Insert(ctx, "workspace_analytics_day", func(next int64) error {
			_, e := tx.ExecContext(ctx, `INSERT INTO workspace_analytics_day(id,tenant_id,appid,ownership,kind,stat_date,payload,state,message,last_success_at,updated_at)
 VALUES (?,?,?,?,?,?,?,?,?,IF(?='ok',NOW(6),NULL),NOW(6))`, next, a.TenantID, a.AppID, a.Binding, d.Kind, d.Date, payload, d.State, d.Message, d.State)
			return e
		})
	case nil:
		_, err = tx.ExecContext(ctx, `UPDATE workspace_analytics_day SET payload=CASE
 WHEN ?<>'ok' THEN payload
 WHEN kind IN ('settlements','publisher_settlements') THEN JSON_MERGE_PATCH(COALESCE(payload,JSON_OBJECT()),?)
 ELSE ? END, state=?,message=?, last_success_at=IF(?='ok',NOW(6),last_success_at),updated_at=NOW(6) WHERE id=?`,
			d.State, payload, payload, d.State, d.Message, d.State, id)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}
