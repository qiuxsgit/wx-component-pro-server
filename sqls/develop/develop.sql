-- develop.sql — wx-component-pro 开发期累积 DDL 脚本
-- 数据库：MySQL 8.0 · 引擎：InnoDB · 字符集：utf8mb4_unicode_ci
-- 约定：所有表主键 BIGINT NOT NULL（有符号，禁止 UNSIGNED；无 AUTO_INCREMENT），由 Redis idgen 在 INSERT 前取号。
-- 约定：负数 id 区间预留给系统预置/特殊语义记录，idgen 只发正数。
-- 约定：禁止使用外键约束，参照完整性与级联删除一律由应用层保证（仅建索引）。
-- 说明：本文件只放**上次归档之后**新增的 DDL，对存量库整份跑即可。
--       攒够一轮后用 /sql-archive 冻结成 release/v<version>.sql，本文件重置为本占位。
-- 上次归档：v0.0.150（已固化为 release/v0.0.150.sql）。

ALTER TABLE tenant ADD COLUMN developer_mode TINYINT NOT NULL DEFAULT 0 COMMENT '工作空间开发者模式';

CREATE TABLE IF NOT EXISTS template_project_source (
  id BIGINT NOT NULL,
  project_id BIGINT NOT NULL,
  source_appid VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_template_project_source (project_id, source_appid)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='模板项目关联的开发小程序';

ALTER TABLE authorizer ADD COLUMN mp_name_audit_id BIGINT NOT NULL DEFAULT 0 COMMENT '最近一次小程序改名审核单，0 表示无审核单';
