-- develop.sql — wx-component-pro 开发期累积 DDL 脚本
-- 数据库：MySQL 8.0 · 引擎：InnoDB · 字符集：utf8mb4_unicode_ci
-- 约定：所有表主键 BIGINT NOT NULL（有符号，禁止 UNSIGNED；无 AUTO_INCREMENT），由 Redis idgen 在 INSERT 前取号。
-- 约定：负数 id 区间预留给系统预置/特殊语义记录，idgen 只发正数。
-- 约定：禁止使用外键约束，参照完整性与级联删除一律由应用层保证（仅建索引）。
-- 说明：本文件只放**上次归档之后**新增的 DDL，对存量库整份跑即可。
--       攒够一轮后用 /sql-archive 冻结成 release/v<version>.sql，本文件重置为本占位。
-- 上次归档：v0.0.40（已固化为 release/v0.0.40.sql）。

-- 官网备案按字段更新，未配置的旧站点仍可单独维护品牌和公众号。
ALTER TABLE platform_setting
    ADD COLUMN icp_number VARCHAR(128) NOT NULL DEFAULT '' COMMENT '完整 ICP 备案号';

ALTER TABLE platform_setting
    ADD COLUMN icp_url VARCHAR(2048) NOT NULL DEFAULT 'https://beian.miit.gov.cn/' COMMENT 'ICP 备案查询链接';

ALTER TABLE platform_setting
    ADD COLUMN police_number VARCHAR(128) NOT NULL DEFAULT '' COMMENT '完整公安备案号';

ALTER TABLE platform_setting
    ADD COLUMN police_url VARCHAR(2048) NOT NULL DEFAULT 'https://beian.mps.gov.cn/#/query/webSearch' COMMENT '公安备案查询链接';

ALTER TABLE platform_setting
    ADD COLUMN police_icon_file_id VARCHAR(32) NOT NULL DEFAULT '' COMMENT '公安备案图标 GFS 文件 ID';

ALTER TABLE platform_setting
    ADD COLUMN police_icon_origin CHAR(64) NOT NULL DEFAULT '' COMMENT '公安备案图标 GFS 来源摘要';

CREATE TABLE IF NOT EXISTS public_site_case (
    id             BIGINT        NOT NULL,
    name           VARCHAR(128)  NOT NULL,
    label          VARCHAR(64)   NOT NULL DEFAULT '',
    description    VARCHAR(1024) NOT NULL,
    screenshots    JSON          NOT NULL COMMENT '按展示顺序保存的 GFS 文件 ID 和来源摘要',
    qrcode_file_id VARCHAR(32)   NOT NULL DEFAULT '',
    qrcode_origin  CHAR(64)      NOT NULL DEFAULT '',
    published      TINYINT       NOT NULL DEFAULT 0 COMMENT '0 下架，1 上架',
    sort_order     INT           NOT NULL,
    created_at     DATETIME(6)   NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    updated_at     DATETIME(6)   NOT NULL DEFAULT CURRENT_TIMESTAMP(6) ON UPDATE CURRENT_TIMESTAMP(6),
    PRIMARY KEY (id),
    KEY idx_public_site_case_published (published, sort_order)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='官网客户案例';
