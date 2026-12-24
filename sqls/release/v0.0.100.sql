-- develop.sql — wx-component-pro 开发期累积 DDL 脚本
-- 数据库：MySQL 8.0 · 引擎：InnoDB · 字符集：utf8mb4_unicode_ci
-- 约定：所有表主键 BIGINT NOT NULL（有符号，禁止 UNSIGNED；无 AUTO_INCREMENT），由 Redis idgen 在 INSERT 前取号。
-- 约定：负数 id 区间预留给系统预置/特殊语义记录，idgen 只发正数。
-- 约定：禁止使用外键约束，参照完整性与级联删除一律由应用层保证（仅建索引）。
-- 说明：本文件只放**上次归档之后**新增的 DDL，对存量库整份跑即可。
--       攒够一轮后用 /sql-archive 冻结成 release/v<version>.sql，本文件重置为本占位。
-- 上次归档：v0.0.90（已固化为 release/v0.0.90.sql）。

CREATE TABLE IF NOT EXISTS storage_config (
    id BIGINT NOT NULL PRIMARY KEY,
    provider VARCHAR(8) NOT NULL DEFAULT '',
    config_json JSON DEFAULT NULL,
    secret_ciphertext TEXT NOT NULL,
    updated_at DATETIME(6) NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
INSERT INTO storage_config (id,secret_ciphertext,updated_at)
SELECT -1,'',NOW(6) WHERE NOT EXISTS (SELECT 1 FROM storage_config WHERE id=-1);

CREATE TABLE IF NOT EXISTS storage_file (
    id BIGINT NOT NULL PRIMARY KEY,
    provider VARCHAR(8) NOT NULL,
    storage_origin CHAR(64) CHARACTER SET ascii NOT NULL,
    file_key VARBINARY(1024) NOT NULL,
    file_name VARCHAR(255) NOT NULL DEFAULT '',
    content_type VARCHAR(128) NOT NULL DEFAULT '',
    file_size BIGINT NOT NULL DEFAULT 0,
    created_at DATETIME(6) NOT NULL,
    UNIQUE KEY uk_storage_object (provider,storage_origin,file_key)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- Retain the old references for the CLI's read-only comparison until cutover.
ALTER TABLE platform_setting ADD COLUMN public_site_icon_storage_id BIGINT NOT NULL DEFAULT 0;
ALTER TABLE platform_setting ADD COLUMN wechat_qrcode_storage_id BIGINT NOT NULL DEFAULT 0;
ALTER TABLE platform_setting ADD COLUMN police_icon_storage_id BIGINT NOT NULL DEFAULT 0;
ALTER TABLE public_site_case MODIFY COLUMN screenshots JSON DEFAULT NULL;
ALTER TABLE public_site_case ADD COLUMN storage_screenshots JSON DEFAULT NULL;
ALTER TABLE public_site_case ADD COLUMN qrcode_storage_id BIGINT NOT NULL DEFAULT 0;
ALTER TABLE workspace_project ADD COLUMN icon_storage_id BIGINT NOT NULL DEFAULT 0;
ALTER TABLE project_node ADD COLUMN file_id BIGINT DEFAULT NULL;
ALTER TABLE image_job ADD COLUMN storage_result JSON DEFAULT NULL;
