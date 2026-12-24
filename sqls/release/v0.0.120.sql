-- develop.sql — wx-component-pro 开发期累积 DDL 脚本
-- 数据库：MySQL 8.0 · 引擎：InnoDB · 字符集：utf8mb4_unicode_ci
-- 约定：所有表主键 BIGINT NOT NULL（有符号，禁止 UNSIGNED；无 AUTO_INCREMENT），由 Redis idgen 在 INSERT 前取号。
-- 约定：负数 id 区间预留给系统预置/特殊语义记录，idgen 只发正数。
-- 约定：禁止使用外键约束，参照完整性与级联删除一律由应用层保证（仅建索引）。
-- 说明：本文件只放**上次归档之后**新增的 DDL，对存量库整份跑即可。
--       攒够一轮后用 /sql-archive 冻结成 release/v<version>.sql，本文件重置为本占位。
-- 上次归档：v0.0.100（已固化为 release/v0.0.100.sql）。

-- 只更新原始预置备注，保留管理员填写的地址和自定义备注。
UPDATE system_config
SET remark = '独立公众号工作台地址，留空将停用公众号工作台入口', updated_at = NOW(6)
WHERE singleton IS NULL AND config_key = 'oa_console_origin'
  AND BINARY remark = '独立公众号工作台地址，留空使用同源 /oa/';
