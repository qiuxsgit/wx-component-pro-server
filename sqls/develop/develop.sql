-- develop.sql — wx-component-pro 开发期累积 DDL 脚本
-- 数据库：MySQL 8.0 · 引擎：InnoDB · 字符集：utf8mb4_unicode_ci
-- 约定：所有表主键 BIGINT NOT NULL（有符号，禁止 UNSIGNED；无 AUTO_INCREMENT），由 Redis idgen 在 INSERT 前取号。
-- 约定：负数 id 区间预留给系统预置/特殊语义记录，idgen 只发正数。
-- 约定：禁止使用外键约束，参照完整性与级联删除一律由应用层保证（仅建索引）。
-- 说明：本文件只放**上次归档之后**新增的 DDL，对存量库整份跑即可。
--       攒够一轮后用 /sql-archive 冻结成 release/v<version>.sql，本文件重置为本占位。
-- 上次归档：v0.0.20（已固化为 release/v0.0.20.sql）。

ALTER TABLE platform_setting
    ADD COLUMN sms_providers_enc TEXT NULL DEFAULT NULL COMMENT '有序短信供应商配置，AES-256-GCM 加密' AFTER sms_daily_limit;

ALTER TABLE platform_setting
    ADD COLUMN console_url VARCHAR(255) NOT NULL DEFAULT '' COMMENT '官网展示的工作台站点地址';

ALTER TABLE account
    ADD COLUMN nickname VARCHAR(40) NOT NULL DEFAULT '' COMMENT '账号昵称',
    ALGORITHM=INSTANT;

ALTER TABLE admin_user
    ADD COLUMN role VARCHAR(8) NOT NULL DEFAULT 'admin' COMMENT 'owner 总管理员 / admin 子管理员';

ALTER TABLE admin_user
    ADD COLUMN owner_marker TINYINT GENERATED ALWAYS AS (CASE WHEN role = 'owner' THEN 1 ELSE NULL END) VIRTUAL;

ALTER TABLE admin_user
    ADD UNIQUE KEY uk_admin_user_owner (owner_marker);

UPDATE admin_user AS u
JOIN (SELECT MIN(id) AS id FROM admin_user HAVING COUNT(*) = 1) AS sole ON sole.id = u.id
SET u.role = 'owner'
WHERE u.status = 1 AND u.role = 'admin'
  AND EXISTS (SELECT 1 FROM system_config WHERE singleton = 'X' AND initialized_at IS NOT NULL);

-- 分开添加列和设置表达式默认值，兼容 MySQL 8 存量表与滚动发布时的旧创建路径。
ALTER TABLE tenant
    ADD COLUMN identifier VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NULL DEFAULT NULL COMMENT '创建后不可更改的工作空间标识';

ALTER TABLE tenant
    ADD COLUMN remark VARCHAR(500) NOT NULL DEFAULT '' COMMENT '工作空间备注';

ALTER TABLE tenant
    ADD UNIQUE KEY uk_tenant_identifier (identifier);

ALTER TABLE tenant
    ALTER COLUMN identifier SET DEFAULT (CONCAT('ws-', LOWER(HEX(RANDOM_BYTES(16)))));

UPDATE tenant
SET identifier = CONCAT('ws-', LOWER(HEX(RANDOM_BYTES(16))))
WHERE identifier IS NULL;

-- 服务商配置保留 singleton='X'，运营设置由 admin-cli migrate-platform-settings 手动预置。
ALTER TABLE system_config
    MODIFY COLUMN singleton CHAR(1) NULL DEFAULT 'X' COMMENT '服务商配置为 X，运营配置为 NULL';

ALTER TABLE system_config
    ADD COLUMN config_key VARCHAR(64) COLLATE utf8mb4_0900_bin NULL DEFAULT NULL COMMENT '运营配置键';

ALTER TABLE system_config
    ADD COLUMN config_value TEXT NULL DEFAULT NULL COMMENT '运营配置值，密钥以密文保存';

ALTER TABLE system_config
    ADD COLUMN remark VARCHAR(500) NOT NULL DEFAULT '' COMMENT '运营配置备注';

ALTER TABLE system_config
    ADD UNIQUE KEY uk_system_config_config_key (config_key);

ALTER TABLE platform_setting
    ADD COLUMN public_site_icon_file_id VARCHAR(32) NOT NULL DEFAULT '' COMMENT '官网图标的 GFS 文件 ID';

ALTER TABLE platform_setting
    ADD COLUMN public_site_icon_origin VARCHAR(512) NOT NULL DEFAULT '' COMMENT '保存官网图标时的 GFS 地址和应用标识';
