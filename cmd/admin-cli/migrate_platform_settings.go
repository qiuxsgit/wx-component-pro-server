package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/config"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
)

type platformSettingsMode uint8

const (
	platformSettingsSeed platformSettingsMode = iota
	platformSettingsRollback
	platformSettingsFromLegacy
)

var errPlatformSettingsUsage = errors.New("usage: admin-cli migrate-platform-settings [--rollback | --from-legacy]")

func parsePlatformSettingsMode(args []string) (platformSettingsMode, error) {
	flags := flag.NewFlagSet("migrate-platform-settings", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	rollback := flags.Bool("rollback", false, "write quotas back to the legacy row")
	fromLegacy := flags.Bool("from-legacy", false, "refresh quotas from the legacy row")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || (*rollback && *fromLegacy) {
		return 0, errPlatformSettingsUsage
	}
	switch {
	case *rollback:
		return platformSettingsRollback, nil
	case *fromLegacy:
		return platformSettingsFromLegacy, nil
	default:
		return platformSettingsSeed, nil
	}
}

func runPlatformSettingsMigration(ctx context.Context, args []string, out io.Writer) error {
	mode, err := parsePlatformSettingsMode(args)
	if err != nil {
		return err
	}
	cfg, err := config.LoadDatabase()
	if err != nil {
		return err
	}
	db, err := database.Open(ctx, cfg)
	if err != nil {
		return errors.New("无法连接平台设置迁移的目标数据库")
	}
	defer db.Close() //nolint:errcheck // CLI 随后退出
	if err := migratePlatformSettings(ctx, db, mode); err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, "平台设置迁移完成")
	return err
}

func migratePlatformSettings(ctx context.Context, db *sql.DB, mode platformSettingsMode) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("开始平台设置迁移事务: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // Commit 后事务已关闭。

	// 同一个预置行锁串行化迁移命令，也保证复制时读取一致的旧额度。
	var legacy platformsetting.Settings
	err = tx.QueryRowContext(ctx, `SELECT tenant_quota_default, sms_daily_limit FROM platform_setting WHERE id=-1 FOR UPDATE`).
		Scan(&legacy.TenantQuotaDefault, &legacy.SMSDailyLimit)
	if errors.Is(err, sql.ErrNoRows) {
		return platformsetting.ErrMissingRow
	}
	if err != nil {
		return fmt.Errorf("读取旧平台设置，确认已执行数据库基线和增量 SQL: %w", err)
	}

	if mode == platformSettingsRollback {
		if err := restoreLegacyPlatformSettings(ctx, tx); err != nil {
			return err
		}
	} else {
		if err := legacy.Validate(); err != nil {
			return fmt.Errorf("旧平台额度非法: %w", err)
		}
		if err := migrateFromLegacyPlatformSettings(ctx, tx, mode, legacy); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("提交平台设置迁移事务: %w", err)
	}
	return nil
}

func migrateFromLegacyPlatformSettings(ctx context.Context, tx *sql.Tx, mode platformSettingsMode, legacy platformsetting.Settings) error {
	type seed struct {
		id         int64
		key, value string
	}
	settings := []seed{
		{-1, platformsetting.KeyTenantQuotaDefault, strconv.Itoa(legacy.TenantQuotaDefault)},
		{-2, platformsetting.KeySMSDailyLimit, strconv.Itoa(legacy.SMSDailyLimit)},
	}
	if mode == platformSettingsSeed {
		settings = append(settings,
			seed{-3, platformsetting.KeyPlatformName, ""},
			seed{-4, platformsetting.KeyGFSURL, ""},
			seed{-5, platformsetting.KeyGFSAppID, ""},
			seed{-6, platformsetting.KeyGFSAppSecret, ""},
			seed{-7, platformsetting.KeyGFSPublicReadSecret, ""},
		)
	}
	for _, s := range settings {
		var id int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM system_config WHERE config_key=?`, s.key).Scan(&id)
		switch {
		case err == nil && mode == platformSettingsFromLegacy:
			_, err = tx.ExecContext(ctx, `UPDATE system_config SET config_value=?, updated_at=NOW(6) WHERE id=?`, s.value, id)
		case errors.Is(err, sql.ErrNoRows) && mode == platformSettingsSeed:
			_, err = tx.ExecContext(ctx, `INSERT INTO system_config (id, singleton, config_key, config_value, created_at, updated_at)
				VALUES (?, NULL, ?, ?, NOW(6), NOW(6))`, s.id, s.key, s.value)
		}
		if err != nil {
			return fmt.Errorf("迁移配置 %s，确认已执行增量 SQL 和首次迁移: %w", s.key, err)
		}
	}
	return nil
}

func restoreLegacyPlatformSettings(ctx context.Context, tx *sql.Tx) error {
	var quota, limit string
	err := tx.QueryRowContext(ctx, `SELECT tenant.config_value, sms.config_value
		FROM system_config tenant CROSS JOIN system_config sms
		WHERE tenant.config_key=? AND sms.config_key=? FOR UPDATE`,
		platformsetting.KeyTenantQuotaDefault, platformsetting.KeySMSDailyLimit).Scan(&quota, &limit)
	if err != nil {
		return fmt.Errorf("读取回滚额度，确认已完成首次迁移: %w", err)
	}
	tenantQuota, err := platformsetting.ParseQuotaValue(platformsetting.KeyTenantQuotaDefault, quota)
	if err != nil {
		return err
	}
	smsLimit, err := platformsetting.ParseQuotaValue(platformsetting.KeySMSDailyLimit, limit)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE platform_setting SET tenant_quota_default=?, sms_daily_limit=?, updated_at=NOW(6) WHERE id=-1`, tenantQuota, smsLimit)
	if err != nil {
		return fmt.Errorf("回写旧平台额度: %w", err)
	}
	return nil
}
