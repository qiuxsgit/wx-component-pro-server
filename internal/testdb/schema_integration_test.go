//go:build integration

package testdb_test

import (
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

// 守住 develop.sql 的多租户部分确实执行过：后面各包的集成测试都假定这些表和列存在。
func TestMultiTenantSchemaPresent(t *testing.T) {
	db := testdb.Open(t)

	tables := []string{
		"account", "tenant", "tenant_member", "tenant_role_permission", "member_authorizer",
		"tenant_invitation", "template_project", "template_project_source", "template_project_tenant", "template_project_assignment", "template_import",
		"platform_setting", "operation_log",
	}
	for _, tb := range tables {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM information_schema.tables
			WHERE table_schema = DATABASE() AND table_name = ?`, tb).Scan(&n); err != nil {
			t.Fatalf("查表 %s 失败: %v", tb, err)
		}
		if n != 1 {
			t.Errorf("缺表 %s", tb)
		}
	}

	columns := [][2]string{
		{"tenant", "developer_mode"}, {"authorizer", "tenant_id"}, {"authorizer", "tenant_bound_at"}, {"authorizer", "mp_name_audit_id"},
		{"callback_event", "tenant_id"}, {"admin_user", "status"}, {"admin_user", "role"}, {"admin_user", "owner_marker"},
	}
	var ownerIndex int
	if err := db.QueryRow(`SELECT COUNT(*) FROM information_schema.statistics
		WHERE table_schema = DATABASE() AND table_name = 'admin_user'
		AND index_name = 'uk_admin_user_owner' AND non_unique = 0 AND column_name = 'owner_marker'`).Scan(&ownerIndex); err != nil || ownerIndex != 1 {
		t.Fatalf("owner unique index count = %d, err = %v", ownerIndex, err)
	}
	for _, col := range columns {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM information_schema.columns
			WHERE table_schema = DATABASE() AND table_name = ? AND column_name = ?`, col[0], col[1]).Scan(&n); err != nil {
			t.Fatalf("查列 %s.%s 失败: %v", col[0], col[1], err)
		}
		if n != 1 {
			t.Errorf("缺列 %s.%s", col[0], col[1])
		}
	}

	var quota, smsLimit int
	if err := db.QueryRow(`SELECT tenant_quota_default, sms_daily_limit FROM platform_setting WHERE id = -1`).
		Scan(&quota, &smsLimit); err != nil {
		t.Fatalf("platform_setting 预置行缺失: %v", err)
	}
}
