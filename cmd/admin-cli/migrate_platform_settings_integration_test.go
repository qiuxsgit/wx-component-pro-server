//go:build integration

package main

import (
	"context"
	"errors"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func TestMigratePlatformSettings(t *testing.T) {
	db := testdb.Open(t)
	ctx := context.Background()
	const keys = `config_key IN ('tenant_quota_default', 'sms_daily_limit', 'platform_name',
		'gfs_url', 'gfs_app_id', 'gfs_app_secret', 'gfs_public_read_secret')`
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := conn.ExecContext(ctx, "CREATE TEMPORARY TABLE platform_settings_backup AS SELECT * FROM system_config WHERE "+keys); err != nil {
		t.Fatal(err)
	}
	var oldTenant, oldSMS int
	if err := db.QueryRow("SELECT tenant_quota_default, sms_daily_limit FROM platform_setting WHERE id=-1").Scan(&oldTenant, &oldSMS); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testdb.Exec(t, db, "DELETE FROM system_config WHERE "+keys)
		if _, err := conn.ExecContext(ctx, "INSERT INTO system_config SELECT * FROM platform_settings_backup"); err != nil {
			t.Error(err)
		}
		testdb.Exec(t, db, "UPDATE platform_setting SET tenant_quota_default=?, sms_daily_limit=? WHERE id=-1", oldTenant, oldSMS)
	})

	assertSetting := func(key, wantValue, wantRemark string) {
		t.Helper()
		var value, remark string
		if err := db.QueryRow("SELECT config_value, remark FROM system_config WHERE config_key=?", key).Scan(&value, &remark); err != nil {
			t.Fatal(err)
		}
		if value != wantValue || remark != wantRemark {
			t.Fatalf("setting %s = %q %q, want %q %q", key, value, remark, wantValue, wantRemark)
		}
	}
	migrate := func(mode platformSettingsMode) {
		t.Helper()
		if err := migratePlatformSettings(ctx, db, mode); err != nil {
			t.Fatal(err)
		}
	}

	testdb.Exec(t, db, "DELETE FROM system_config WHERE "+keys)
	testdb.Exec(t, db, "UPDATE platform_setting SET tenant_quota_default=DEFAULT, sms_daily_limit=DEFAULT WHERE id=-1")
	migrate(platformSettingsSeed)
	assertSetting("tenant_quota_default", "1", "")
	assertSetting("sms_daily_limit", "500", "")
	assertSetting("platform_name", "", "")
	var old int
	if err := db.QueryRow("SELECT COUNT(*) FROM system_config WHERE LEFT(config_key,4)='gfs_'").Scan(&old); err != nil || old != 0 {
		t.Fatalf("legacy keys %d: %v", old, err)
	}

	testdb.Exec(t, db, "DELETE FROM system_config WHERE "+keys)
	testdb.Exec(t, db, "UPDATE platform_setting SET tenant_quota_default=0, sms_daily_limit=0 WHERE id=-1")
	migrate(platformSettingsSeed)
	assertSetting("tenant_quota_default", "0", "")
	assertSetting("sms_daily_limit", "0", "")

	testdb.Exec(t, db, "UPDATE system_config SET config_value='7', remark='edited' WHERE config_key='tenant_quota_default'")
	testdb.Exec(t, db, "UPDATE system_config SET config_value='87', remark='quota' WHERE config_key='sms_daily_limit'")
	testdb.Exec(t, db, "UPDATE system_config SET config_value='Example', remark='brand' WHERE config_key='platform_name'")
	migrate(platformSettingsSeed)
	assertSetting("tenant_quota_default", "7", "edited")
	assertSetting("sms_daily_limit", "87", "quota")

	migrate(platformSettingsRollback)
	var quota, sms int
	if err := db.QueryRow("SELECT tenant_quota_default, sms_daily_limit FROM platform_setting WHERE id=-1").Scan(&quota, &sms); err != nil || quota != 7 || sms != 87 {
		t.Fatalf("rollback legacy values = %d / %d, %v", quota, sms, err)
	}
	testdb.Exec(t, db, "UPDATE platform_setting SET tenant_quota_default=4, sms_daily_limit=0 WHERE id=-1")
	migrate(platformSettingsFromLegacy)
	assertSetting("tenant_quota_default", "4", "edited")
	assertSetting("sms_daily_limit", "0", "quota")
	assertSetting("platform_name", "Example", "brand")

	testdb.Exec(t, db, "UPDATE system_config SET config_value='8' WHERE config_key='tenant_quota_default'")
	testdb.Exec(t, db, "UPDATE system_config SET config_value='bad' WHERE config_key='sms_daily_limit'")
	if err := migratePlatformSettings(ctx, db, platformSettingsRollback); err == nil {
		t.Fatal("rollback accepted invalid data")
	}
	if err := db.QueryRow("SELECT tenant_quota_default, sms_daily_limit FROM platform_setting WHERE id=-1").Scan(&quota, &sms); err != nil || quota != 4 || sms != 0 {
		t.Fatalf("failed rollback changed legacy values: %d / %d, %v", quota, sms, err)
	}

	var conflictingID int64
	if err := db.QueryRow("SELECT id FROM system_config WHERE config_key='platform_name'").Scan(&conflictingID); err != nil {
		t.Fatal(err)
	}
	testdb.Exec(t, db, "DELETE FROM system_config WHERE "+keys)
	testdb.Exec(t, db, "INSERT INTO system_config (id, singleton, config_key, config_value, created_at, updated_at) VALUES (?, NULL, 'migrate_test_conflict', '', NOW(6), NOW(6))", conflictingID)
	t.Cleanup(func() {
		testdb.Exec(t, db, "DELETE FROM system_config WHERE id=? AND config_key='migrate_test_conflict'", conflictingID)
	})
	if err := migratePlatformSettings(ctx, db, platformSettingsSeed); err == nil {
		t.Fatal("migration succeeded despite a primary key conflict")
	}
	var inserted int
	if err := db.QueryRow("SELECT COUNT(*) FROM system_config WHERE " + keys).Scan(&inserted); err != nil || inserted != 0 {
		t.Fatalf("migration left partially inserted settings: %d, %v", inserted, err)
	}
}

func TestMigratePlatformSettingsRejectsConflictingFlags(t *testing.T) {
	if _, err := parsePlatformSettingsMode([]string{"--rollback", "--from-legacy"}); !errors.Is(err, errPlatformSettingsUsage) {
		t.Fatalf("parsePlatformSettingsMode = %v", err)
	}
}
