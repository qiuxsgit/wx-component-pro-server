-- develop.sql — wx-component-pro 开发期累积 DDL 脚本
-- 数据库：MySQL 8.0 · 引擎：InnoDB · 字符集：utf8mb4_unicode_ci
-- 约定：所有表主键 BIGINT NOT NULL（有符号，禁止 UNSIGNED；无 AUTO_INCREMENT），由 Redis idgen 在 INSERT 前取号。
-- 约定：负数 id 区间预留给系统预置/特殊语义记录，idgen 只发正数。
-- 约定：禁止使用外键约束，参照完整性与级联删除一律由应用层保证（仅建索引）。
-- 说明：本文件只放**上次归档之后**新增的 DDL，对存量库整份跑即可。
--       攒够一轮后用 /sql-archive 冻结成 release/v<version>.sql，本文件重置为本占位。
-- 上次归档：v0.0.160（已固化为 release/v0.0.160.sql）。

CREATE TABLE IF NOT EXISTS open_account (
  id BIGINT NOT NULL,
  tenant_id BIGINT NOT NULL,
  open_appid VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  name VARCHAR(128) NOT NULL DEFAULT '',
  source VARCHAR(16) NOT NULL,
  checked_at DATETIME(6) NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_open_account_target (tenant_id,open_appid)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- 每个授权方仅一行 active=1。历史版本置 NULL，保留主键避免计数器回退复用旧身份。
CREATE TABLE IF NOT EXISTS open_account_binding (
  binding_id BIGINT NOT NULL,
  appid VARCHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  active TINYINT DEFAULT 1,
  tenant_id BIGINT NOT NULL,
  ownership VARCHAR(32) NOT NULL,
  state VARCHAR(16) NOT NULL,
  open_appid VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT '',
  checked_at DATETIME(6) NULL,
  check_failed TINYINT NOT NULL DEFAULT 0,
  pending_action VARCHAR(16) NOT NULL DEFAULT '',
  previous_open_appid VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT '',
  pending_name VARCHAR(128) NOT NULL DEFAULT '',
  PRIMARY KEY (binding_id),
  UNIQUE KEY uk_open_binding_current (appid,active),
  KEY idx_open_binding_tenant (tenant_id,active)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
