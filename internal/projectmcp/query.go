package projectmcp

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"slices"
	"strconv"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/aicredit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpversion"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

func id(n int64) string { return strconv.FormatInt(n, 10) }
func (d Services) query(ctx context.Context, s *project.Store, i project.Identity, a access, name string, t target, in arguments) (any, error) {
	tid := i.TenantID
	tenants := tenant.NewRepository(s.DB, s.IDs)
	switch name {
	case "get_project":
		if !i.Allows(in.ProjectID, false) {
			return nil, tenant.ErrForbidden
		}
		list, err := s.List(ctx, i.Actor)
		if err != nil {
			return nil, err
		}
		for _, p := range list {
			if p.ID == in.ProjectID {
				p.MemberIDs = nil
				return p, nil
			}
		}
		return nil, tenant.ErrForbidden
	case "get_workspace":
		w, err := tenants.Get(ctx, tid)
		if err != nil {
			return nil, err
		}
		return map[string]any{"id": id(tid), "name": w.Name, "identifier": w.Identifier, "remark": w.Remark, "role": a.role.String()}, nil
	case "get_my_permissions":
		visible := map[string][]string{}
		for _, names := range actions {
			for _, n := range names {
				if a.visible(n) {
					visible[n] = []string{}
					if !a.allowed(n, target{}) {
						for _, acct := range a.accounts {
							if a.allowed(n, acct) {
								visible[n] = append(visible[n], acct.AppID)
							}
						}
					}
				}
			}
		}
		return map[string]any{"role": a.role.String(), "tools": visible}, nil
	case "list_members":
		list, err := tenants.ListMembers(ctx, tid)
		if err != nil {
			return nil, err
		}
		out := []map[string]any{}
		for _, m := range list {
			out = append(out, map[string]any{"account_id": id(m.AccountID), "phone": account.MaskPhone(m.Phone), "role": m.Role.String()})
		}
		return out, nil
	case "list_roles", "get_member_permissions":
		roles := []tenantperm.Role{tenantperm.RoleOwner, tenantperm.RoleAdmin, tenantperm.RoleUser}
		if name == "get_member_permissions" {
			m, err := tenants.GetMember(ctx, tid, in.AccountID)
			if err != nil {
				return nil, err
			}
			roles = []tenantperm.Role{m.Role}
		}
		out := map[string][]tenantperm.Key{}
		for _, r := range roles {
			if r == tenantperm.RoleOwner {
				for _, p := range tenantperm.Catalog() {
					out[r.String()] = append(out[r.String()], p.Key)
				}
			} else {
				keys, err := tenants.RolePermissions(ctx, tid, r)
				if err != nil {
					return nil, err
				}
				out[r.String()] = keys
			}
		}
		return out, nil
	case "list_authorizers":
		return a.accounts, nil
	case "get_authorizer":
		return t, nil
	case "get_authorizer_permissions":
		return map[string]any{"appid": t.AppID, "func_ids": t.Funcs}, nil
	case "diagnose_authorizer", "get_dispatch_config":
		if !a.has(tenantperm.DispatchManage) {
			return map[string]any{"account": t, "active_binding": t.Binding != "", "reauthorization_required": t.Status != 1}, nil
		}
		var endpoint string
		var enabled bool
		err := s.DB.QueryRowContext(ctx, `SELECT e.url,e.enabled FROM authorizer_endpoint e JOIN authorizer a ON e.authorizer_appid=a.appid WHERE a.tenant_id=? AND a.appid=?`, tid, t.AppID).Scan(&endpoint, &enabled)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		out := map[string]any{"configured": err == nil, "enabled": enabled}
		if u, e := url.Parse(endpoint); e == nil {
			out["host"] = u.Hostname()
		}
		if name == "diagnose_authorizer" {
			out["account"] = t
			out["active_binding"] = t.Binding != ""
			out["reauthorization_required"] = t.Status != 1
		}
		return out, nil
	case "get_credit_balance":
		return aicredit.NewRepository(s.DB, s.IDs).Balance(ctx, tid)
	case "list_credit_ledger":
		if !slices.Contains([]string{"", "gain", "spend"}, in.Filter) || (in.BeforeID == 0) != (in.BeforeAt == 0) || in.BeforeID < 0 || in.BeforeAt < 0 {
			return nil, project.ErrInput
		}
		return aicredit.NewRepository(s.DB, s.IDs).ListLedger(ctx, tid, in.Filter, aicredit.LedgerCursor{ID: in.BeforeID, RecordedAt: in.BeforeAt}, in.Limit)
	case "list_operation_logs":
		rows, _, err := oplog.NewRepository(s.DB, s.IDs).List(ctx, tid, oplog.Filter{Limit: in.Limit, Offset: in.Offset})
		if err != nil {
			return nil, err
		}
		out := []map[string]any{}
		for _, r := range rows {
			if _, ok := a.account(r.Target.AppID); r.Target.AppID != "" && !ok {
				continue
			}
			out = append(out, map[string]any{"action": r.Action, "actor_id": id(r.Actor.ID), "appid": r.Target.AppID, "request_id": r.RequestID, "result": r.Result, "error_code": r.ErrorCode, "created_at": r.CreatedAt})
		}
		return out, nil
	}
	return d.miniProgram(ctx, s, tid, name, t.AppID, in)
}

func mpView(v *mpversion.Version) any {
	if v == nil {
		return nil
	}
	return map[string]any{"id": id(v.ID), "template_id": id(v.TemplateID), "version": v.UserVersion, "stage": v.Stage, "audit_id": id(v.AuditID), "audit_reason": v.AuditReason, "auto_release": v.AutoRelease, "auto_release_status": v.AutoReleaseStatus, "created_at": v.CreatedAt, "released_at": v.ReleasedAt}
}
func (d Services) miniProgram(ctx context.Context, s *project.Store, tid int64, name, app string, in arguments) (any, error) {
	if d.MP == nil {
		return nil, operationError("MP_UNAVAILABLE")
	}
	svc, err := d.MP(ctx)
	if err != nil {
		return nil, err
	}
	switch name {
	case "get_mp_version_status":
		x, err := svc.Slots(ctx, app)
		if err != nil {
			return nil, err
		}
		return map[string]any{"trial": mpView(x.Trial), "auditing": mpView(x.Auditing), "approved": mpView(x.Approved), "released": mpView(x.Released)}, nil
	case "list_mp_versions", "list_mp_audits":
		vs, total, err := svc.ListVersions(ctx, app, name == "list_mp_audits", in.Limit, in.Offset)
		if err != nil {
			return nil, err
		}
		out := []any{}
		for _, v := range vs {
			out = append(out, mpView(v))
		}
		return map[string]any{"items": out, "total": total}, nil
	case "get_mp_categories":
		return svc.Categories(ctx, app)
	case "get_mp_privacy":
		ps, err := svc.Privacy(ctx, app, max(1, in.Privacy))
		if err != nil {
			return nil, err
		}
		return map[string]any{"code_exist": ps.CodeExist, "privacy_list": ps.PrivacyList, "update_time": ps.UpdateTime, "setting_list": ps.SettingList}, nil
	case "list_templates":
		list, err := svc.Templates(ctx, -1)
		if err != nil {
			return nil, err
		}
		ids := make([]int64, len(list))
		for idx, x := range list {
			ids[idx] = x.TemplateID
		}
		policies, err := mpdev.NewTemplateProjectRepository(s.DB, s.IDs).Policies(ctx, ids)
		if err != nil {
			return nil, err
		}
		out := []map[string]any{}
		for _, x := range list {
			if policies[x.TemplateID].VisibleTo(tid) {
				out = append(out, map[string]any{"template_id": id(x.TemplateID), "version": x.UserVersion, "description": x.UserDesc, "create_time": x.CreateTime})
			}
		}
		return out, nil
	}
	return nil, tenant.ErrForbidden
}
