-- develop.sql — wx-component-pro 开发期累积 DDL 脚本
-- 数据库：MySQL 8.0 · 引擎：InnoDB · 字符集：utf8mb4_unicode_ci
-- 约定：所有表主键 BIGINT NOT NULL（有符号，禁止 UNSIGNED；无 AUTO_INCREMENT），由 Redis idgen 在 INSERT 前取号。
-- 约定：负数 id 区间预留给系统预置/特殊语义记录，idgen 只发正数。
-- 约定：禁止使用外键约束，参照完整性与级联删除一律由应用层保证（仅建索引）。
-- 说明：本文件只放**上次归档之后**新增的 DDL，对存量库整份跑即可。
--       攒够一轮后用 /sql-archive 冻结成 release/v<version>.sql，本文件重置为本占位。

-- 工作空间分析。存量普通角色不自动获得访问分析或广告收益权限。
CREATE TABLE IF NOT EXISTS workspace_analytics_day (
  id BIGINT NOT NULL,
  tenant_id BIGINT NOT NULL,
  appid VARCHAR(32) COLLATE utf8mb4_bin NOT NULL,
  ownership BIGINT NOT NULL COMMENT 'tenant_bound_at UnixMicro',
  kind VARCHAR(24) NOT NULL,
  stat_date DATE NOT NULL,
  payload JSON NULL COMMENT '最近一次成功数据',
  state VARCHAR(16) NOT NULL,
  message VARCHAR(255) NOT NULL DEFAULT '',
  last_success_at DATETIME(6) NULL,
  updated_at DATETIME(6) NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_analytics_day (tenant_id,appid,ownership,kind,stat_date)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
-- 上次归档：v0.0.170（已固化为 release/v0.0.170.sql）。
