-- develop.sql — wx-component-pro 开发期累积 DDL 脚本
-- 数据库：MySQL 8.0 · 引擎：InnoDB · 字符集：utf8mb4_unicode_ci
-- 约定：所有表主键 BIGINT NOT NULL（有符号，禁止 UNSIGNED；无 AUTO_INCREMENT），由 Redis idgen 在 INSERT 前取号。
-- 约定：负数 id 区间预留给系统预置/特殊语义记录，idgen 只发正数。
-- 约定：禁止使用外键约束，参照完整性与级联删除一律由应用层保证（仅建索引）。
-- 说明：本文件只放**上次归档之后**新增的 DDL，对存量库整份跑即可。
--       攒够一轮后用 /sql-archive 冻结成 release/v<version>.sql，本文件重置为本占位。
-- 上次归档：v0.0.290（已固化为 release/v0.0.290.sql）。

ALTER TABLE tenant_access_key ADD COLUMN allow_code2session TINYINT NOT NULL DEFAULT 0;

CREATE TABLE IF NOT EXISTS mp_login_user (
  id BIGINT NOT NULL,
  tenant_id BIGINT NOT NULL,
  appid VARCHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  ownership VARCHAR(32) NOT NULL,
  openid VARBINARY(128) NOT NULL,
  first_seen_at DATETIME(6) NOT NULL,
  last_seen_at DATETIME(6) NOT NULL,
  exchange_count BIGINT NOT NULL DEFAULT 1,
  PRIMARY KEY (id),
  UNIQUE KEY uk_mp_login_user (tenant_id,appid,ownership,openid),
  KEY idx_mp_login_recent (tenant_id,appid,ownership,last_seen_at DESC,openid)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- 旧申请均为工作台发起的主体复用。直注册不占用公众号来源槽位。
ALTER TABLE mp_registration_attempt
    ADD COLUMN kind VARCHAR(16) NOT NULL DEFAULT 'official',
    ADD COLUMN platform_actor BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN actor_version BIGINT NULL,
    ADD COLUMN subject_hash BINARY(32) NULL,
    ADD COLUMN active_subject BINARY(32) GENERATED ALWAYS AS
        (IF(status IN ('processing','awaiting_confirmation','unknown'),subject_hash,NULL)) STORED,
    ADD COLUMN direct_data TEXT NULL COMMENT '加密的注册资料、微信任务与限时核验链接',
    ADD COLUMN checked_at DATETIME(6) NULL,
    ADD COLUMN resolution TEXT NULL COMMENT '平台核实依据密文',
    ADD COLUMN events JSON NULL,
    ADD UNIQUE KEY uk_mp_registration_active_subject (active_subject),
    ADD KEY idx_mp_registration_result (registration_appid,status),
    ADD KEY idx_mp_registration_subject (subject_hash,created_at),
    ADD KEY idx_mp_registration_space (tenant_id,created_at);

INSERT INTO system_config (id, singleton, config_key, config_value, remark, created_at, updated_at)
SELECT -19, NULL, 'integration_origin', '', '工作台访问密钥和官网接口文档展示的服务商 HTTPS 根地址', NOW(6), NOW(6)
WHERE NOT EXISTS (SELECT 1 FROM system_config WHERE config_key='integration_origin');
