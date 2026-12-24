-- develop.sql — wx-component-pro 开发期累积 DDL 脚本
-- 数据库：MySQL 8.0 · 引擎：InnoDB · 字符集：utf8mb4_unicode_ci
-- 约定：所有表主键 BIGINT NOT NULL（有符号，禁止 UNSIGNED；无 AUTO_INCREMENT），由 Redis idgen 在 INSERT 前取号。
-- 约定：负数 id 区间预留给系统预置/特殊语义记录，idgen 只发正数。
-- 约定：禁止使用外键约束，参照完整性与级联删除一律由应用层保证（仅建索引）。
-- 说明：本文件只放**上次归档之后**新增的 DDL，对存量库整份跑即可。
--       攒够一轮后用 /sql-archive 冻结成 release/v<version>.sql，本文件重置为本占位。
-- 上次归档：v0.0.50（已固化为 release/v0.0.50.sql）。

-- 统一生图。存量模型默认不启用，由管理员显式选择协议。
ALTER TABLE oa_model ADD COLUMN image_adapter VARCHAR(24) NOT NULL DEFAULT '';
UPDATE system_config SET remark='平台对外访问地址'
 WHERE singleton IS NULL AND config_key='platform_base_url' AND remark LIKE '%ToAPIs%';

CREATE TABLE IF NOT EXISTS image_job (
    id BIGINT NOT NULL,
    tenant_id BIGINT NOT NULL,
    actor_id BIGINT NOT NULL,
    appid VARCHAR(64) NOT NULL,
    request_key VARCHAR(64) NOT NULL,
    fingerprint CHAR(64) NOT NULL,
    credit_id BIGINT NOT NULL,
    state VARCHAR(20) NOT NULL,
    snapshot JSON NOT NULL,
    task_id VARCHAR(128) NOT NULL DEFAULT '',
    result JSON NULL,
    next_at DATETIME(3) NULL,
    lease_until DATETIME(3) NULL,
    revision BIGINT NOT NULL DEFAULT 0,
    created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (id),
    UNIQUE KEY uk_image_job_request (tenant_id,actor_id,appid,request_key),
    KEY idx_image_job_due (state,next_at,id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
