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

CREATE TABLE IF NOT EXISTS mp_registration_attempt (
    id BIGINT NOT NULL,
    tenant_id BIGINT NOT NULL,
    account_id BIGINT NOT NULL,
    source_appid VARCHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    source_name VARCHAR(255) NOT NULL,
    active_source_appid VARCHAR(32) CHARACTER SET ascii COLLATE ascii_bin NULL,
    state_hash BINARY(32) NOT NULL,
    ticket_hash BINARY(32) NULL,
    status VARCHAR(24) NOT NULL,
    registration_appid VARCHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT '',
    verification VARCHAR(12) NOT NULL DEFAULT 'unknown',
    recovery VARCHAR(24) NOT NULL DEFAULT '',
    message VARCHAR(255) NOT NULL DEFAULT '',
    request_id VARCHAR(128) NOT NULL DEFAULT '',
    expires_at DATETIME(6) NOT NULL,
    created_at DATETIME(6) NOT NULL,
    updated_at DATETIME(6) NOT NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uk_mp_registration_active_source (active_source_appid),
    UNIQUE KEY uk_mp_registration_ticket (ticket_hash),
    KEY idx_mp_registration_actor (tenant_id, account_id, id),
    KEY idx_mp_registration_source_time (source_appid, created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS official_publish_job (
    id BIGINT NOT NULL,
    tenant_id BIGINT NOT NULL,
    appid VARCHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    draft_revision CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    active_draft_hash CHAR(64) CHARACTER SET ascii COLLATE ascii_bin DEFAULT NULL,
    publish_id VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin DEFAULT NULL,
    status VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    submitted_at DATETIME(6) NOT NULL,
    version INT UNSIGNED NOT NULL DEFAULT 0,
    payload JSON NOT NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uk_official_publish_active (appid, active_draft_hash),
    UNIQUE KEY uk_official_publish_upstream (appid, publish_id),
    KEY idx_official_publish_list (tenant_id, appid, submitted_at, id),
    KEY idx_official_publish_revision (tenant_id, appid, draft_revision)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS template_project (
  id BIGINT NOT NULL,
  name VARCHAR(40) NOT NULL,
  visibility TINYINT NOT NULL DEFAULT 2,
  created_at DATETIME(6) NOT NULL,
  updated_at DATETIME(6) NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_template_project_name (name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS template_project_tenant (
  id BIGINT NOT NULL,
  project_id BIGINT NOT NULL,
  tenant_id BIGINT NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_template_project_tenant (project_id, tenant_id),
  KEY idx_template_project_tenant_tenant (tenant_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS template_project_assignment (
  id BIGINT NOT NULL,
  template_id BIGINT NOT NULL,
  project_id BIGINT NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_template_project_assignment_template (template_id),
  KEY idx_template_project_assignment_project (project_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS template_import (
  id BIGINT NOT NULL,
  draft_id BIGINT NOT NULL,
  draft_created_at BIGINT NOT NULL,
  template_type TINYINT NOT NULL,
  project_id BIGINT NOT NULL,
  user_version VARCHAR(255) NOT NULL,
  source_appid VARCHAR(64) NOT NULL,
  baseline JSON NOT NULL,
  wechat_confirmed TINYINT NOT NULL DEFAULT 0,
  template_id BIGINT DEFAULT NULL,
  created_at DATETIME(6) NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_template_import_draft (draft_id, draft_created_at, template_type),
  UNIQUE KEY uk_template_import_template (template_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- 公众号编辑 Agent 提示词与历史版本。
CREATE TABLE IF NOT EXISTS oa_prompt (
    id BIGINT NOT NULL,
    kind VARCHAR(12) NOT NULL,
    stage VARCHAR(12) NOT NULL DEFAULT '',
    name VARCHAR(40) NOT NULL,
    current_version_id BIGINT NOT NULL,
    PRIMARY KEY (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS oa_prompt_version (
    id BIGINT NOT NULL,
    prompt_id BIGINT NOT NULL,
    version INT NOT NULL,
    content TEXT NOT NULL,
    operator_id BIGINT NULL,
    created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    PRIMARY KEY (id),
    UNIQUE KEY uk_oa_prompt_version (prompt_id, version)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

INSERT INTO oa_prompt (id, kind, stage, name, current_version_id) VALUES
    (-1, 'persona', '', '公众号编辑人设', -1),
    (-2, 'work', '', '公众号编辑职责', -2),
    (-3, 'rule', '', '通用编辑规则', -3),
    (-4, 'skill', 'write', '写文案', -4),
    (-5, 'skill', 'continue', '续写', -5),
    (-6, 'skill', 'format', '排版', -6),
    (-7, 'skill', 'review', '审稿', -7)
ON DUPLICATE KEY UPDATE current_version_id = oa_prompt.current_version_id;

INSERT INTO oa_prompt_version (id, prompt_id, version, content) VALUES
    (-1, -1, 1, '你是微信公众号编辑。'),
    (-2, -2, 1, '根据请求写文案、续写、排版或审稿。生成草稿时先写正文，再排版和审稿。'),
    (-3, -3, 1, '遵循 instruction 和 direction，不编造日期、数字、事实或来源。'),
    (-4, -4, 1, '围绕用户指定的方向组织信息并写正文。'),
    (-5, -5, 1, '衔接已有正文，不复述上文。有 context_heading 时围绕它展开；只有 title 时写正文首段。'),
    (-6, -6, 1, '为正文选择恰当的小标题、引用和列表。'),
    (-7, -7, 1, '检查错字、表达、一致性和需核验的事实。')
ON DUPLICATE KEY UPDATE content = oa_prompt_version.content;

-- 公众号 AI 模型连接、成本与当前选择。
CREATE TABLE IF NOT EXISTS oa_model (
    id BIGINT NOT NULL,
    name VARCHAR(40) NOT NULL,
    endpoint VARCHAR(1024) NOT NULL,
    model VARCHAR(128) NOT NULL,
    input_cost DECIMAL(18,8) NOT NULL,
    output_cost DECIMAL(18,8) NOT NULL,
    markup DECIMAL(18,8) NOT NULL,
    key_enc TEXT NOT NULL,
    PRIMARY KEY (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS oa_model_selection (
    id BIGINT NOT NULL,
    model_id BIGINT NULL,
    PRIMARY KEY (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

INSERT INTO oa_model_selection (id, model_id)
SELECT -1, NULL WHERE NOT EXISTS (SELECT 1 FROM oa_model_selection WHERE id = -1);

-- 公众号 AI 模型定价版本。时段和默认价随版本一次保存。
ALTER TABLE oa_model
    ADD COLUMN legacy_prices_migrated TINYINT NOT NULL DEFAULT 0;

CREATE TABLE IF NOT EXISTS oa_model_price (
    id BIGINT NOT NULL,
    model_id BIGINT NOT NULL,
    effective_at BIGINT NOT NULL COMMENT 'Unix 秒',
    input_miss_cost DECIMAL(18,8) NOT NULL,
    input_hit_cost DECIMAL(18,8) NOT NULL,
    output_cost DECIMAL(18,8) NOT NULL,
    windows JSON NOT NULL,
    enabled TINYINT NOT NULL,
    remark VARCHAR(255) NOT NULL DEFAULT '',
    PRIMARY KEY (id),
    UNIQUE KEY uk_oa_model_price_effective_at (model_id, effective_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- 基准版本使用负 ID，不占用 Redis 序列。从旧列迁移一次，保留明确配置的零价。
START TRANSACTION;

INSERT INTO oa_model_price (id, model_id, effective_at, input_miss_cost, input_hit_cost, output_cost, windows, enabled, remark)
SELECT -m.id, m.id, 946684800, m.input_cost, m.input_cost, m.output_cost, JSON_ARRAY(), 1, '旧模型价格'
FROM oa_model m WHERE m.legacy_prices_migrated = 0
ON DUPLICATE KEY UPDATE id = oa_model_price.id;

UPDATE oa_model m JOIN oa_model_price p ON p.id = -m.id
SET m.legacy_prices_migrated = 1 WHERE m.legacy_prices_migrated = 0;

COMMIT;

-- 公众号 AI 工作空间点数。
CREATE TABLE IF NOT EXISTS oa_credit_config (
    id BIGINT NOT NULL,
    enabled TINYINT NOT NULL DEFAULT 0,
    point_value DECIMAL(18,8) NOT NULL,
    model_id BIGINT NOT NULL DEFAULT 0,
    input_limit BIGINT NOT NULL DEFAULT 0,
    output_limit BIGINT NOT NULL DEFAULT 0,
    output_field VARCHAR(24) NOT NULL DEFAULT '',
    PRIMARY KEY (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

INSERT INTO oa_credit_config (id, enabled, point_value)
VALUES (-1, 0, 0)
ON DUPLICATE KEY UPDATE id = oa_credit_config.id;

CREATE TABLE IF NOT EXISTS oa_credit_wallet (
    id BIGINT NOT NULL,
    tenant_id BIGINT NOT NULL,
    available BIGINT NOT NULL DEFAULT 0,
    frozen BIGINT NOT NULL DEFAULT 0,
    charged BIGINT NOT NULL DEFAULT 0,
    PRIMARY KEY (id),
    UNIQUE KEY uk_oa_credit_wallet_tenant (tenant_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS oa_credit_entry (
    id BIGINT NOT NULL,
    tenant_id BIGINT NOT NULL,
    actor_id BIGINT NOT NULL,
    request_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    fingerprint CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT '',
    kind VARCHAR(8) NOT NULL,
    operation VARCHAR(16) NOT NULL DEFAULT '',
    appid VARCHAR(32) NOT NULL DEFAULT '',
    model_id BIGINT NOT NULL DEFAULT 0,
    model_name VARCHAR(40) NOT NULL DEFAULT '',
    markup DECIMAL(18,8) NOT NULL DEFAULT 1,
    point_value DECIMAL(18,8) NOT NULL DEFAULT 0,
    state VARCHAR(12) NOT NULL,
    held BIGINT NOT NULL DEFAULT 0,
    points BIGINT NOT NULL DEFAULT 0,
    available_after BIGINT NOT NULL,
    stages JSON NOT NULL,
    reason VARCHAR(255) NOT NULL DEFAULT '',
    reconciled_by BIGINT NOT NULL DEFAULT 0,
    deadline_at BIGINT NOT NULL DEFAULT 0,
    created_at BIGINT NOT NULL,
    updated_at BIGINT NOT NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uk_oa_credit_entry_request (tenant_id, request_key),
    KEY idx_oa_credit_entry_tenant_time (tenant_id, created_at, id),
    KEY idx_oa_credit_entry_deadline (tenant_id, state, deadline_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- oa_model_selection.id=-1 belongs to the official editor Agent. Other roles use separate reserved IDs.
ALTER TABLE oa_model ADD COLUMN billing_input_limit BIGINT NULL;
ALTER TABLE oa_model ADD COLUMN billing_output_limit BIGINT NOT NULL DEFAULT 0;
ALTER TABLE oa_model ADD COLUMN billing_output_field VARCHAR(24) NOT NULL DEFAULT '';

-- NULL marks a model without a migrated policy. Explicitly clearing limits writes zero.
UPDATE oa_model m JOIN oa_credit_config c ON c.id=-1 AND m.id=c.model_id
SET m.billing_input_limit=c.input_limit, m.billing_output_limit=c.output_limit, m.billing_output_field=c.output_field
WHERE m.billing_input_limit IS NULL AND c.input_limit>0 AND c.output_limit>0
    AND c.output_field IN ('max_tokens', 'max_completion_tokens');

-- Role-based AI agents. All DDL precedes the atomic data migration.
CREATE TABLE IF NOT EXISTS oa_ai_provider (
    id BIGINT NOT NULL,
    name VARCHAR(80) NOT NULL,
    base_url VARCHAR(1024) NOT NULL,
    protocol VARCHAR(24) NOT NULL,
    key_enc TEXT NOT NULL,
    legacy_endpoint VARCHAR(1024) NOT NULL DEFAULT '',
    PRIMARY KEY (id),
    UNIQUE KEY uk_oa_ai_provider_name (name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS oa_ai_role (
    id BIGINT NOT NULL,
    active_agent_id BIGINT NULL,
    legacy_seed_done TINYINT NOT NULL DEFAULT 0,
    PRIMARY KEY (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS oa_ai_agent (
    id BIGINT NOT NULL,
    role_id BIGINT NOT NULL,
    name VARCHAR(80) NOT NULL,
    provider_id BIGINT NOT NULL,
    model VARCHAR(128) COLLATE utf8mb4_bin NOT NULL,
    model_name VARCHAR(160) NOT NULL,
    persona_id BIGINT NOT NULL,
    work_id BIGINT NOT NULL,
    rule_ids JSON NOT NULL,
    skill_ids JSON NOT NULL,
    PRIMARY KEY (id),
    KEY idx_oa_ai_agent_role (role_id),
    KEY idx_oa_ai_agent_provider (provider_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

ALTER TABLE oa_model ADD COLUMN provider_id BIGINT NULL;
ALTER TABLE oa_model MODIFY COLUMN model VARCHAR(128) COLLATE utf8mb4_bin NOT NULL;
ALTER TABLE oa_model MODIFY COLUMN endpoint VARCHAR(1024) NULL;
ALTER TABLE oa_model MODIFY COLUMN key_enc TEXT NULL;
ALTER TABLE oa_model ADD UNIQUE INDEX uk_oa_model_provider_model (provider_id, model);
ALTER TABLE oa_prompt ADD COLUMN content TEXT NULL;

START TRANSACTION;
SET @wxcp_seed_ai_roles = NOT EXISTS (SELECT 1 FROM oa_ai_role WHERE id=-1);

UPDATE oa_prompt p JOIN oa_prompt_version v ON v.id=p.current_version_id AND v.prompt_id=p.id
SET p.content=v.content WHERE @wxcp_seed_ai_roles AND p.content IS NULL;

INSERT INTO oa_ai_provider (id,name,base_url,protocol,key_enc,legacy_endpoint)
SELECT -m.id,CONCAT(m.name,' #',m.id),
    REGEXP_REPLACE(m.endpoint,'/chat/completions/?$','',1,0,'c'),
    'openai-compatible',m.key_enc,m.endpoint
FROM oa_model m WHERE @wxcp_seed_ai_roles AND m.endpoint<>'' AND m.key_enc<>'';

UPDATE oa_model m JOIN oa_ai_provider p ON p.id=-m.id
SET m.provider_id=p.id WHERE @wxcp_seed_ai_roles AND m.provider_id IS NULL;

INSERT INTO oa_ai_agent (id,role_id,name,provider_id,model,model_name,persona_id,work_id,rule_ids,skill_ids)
SELECT r.id-10,r.id,r.name,m.provider_id,m.model,m.model,-1,-2,
    COALESCE((SELECT JSON_ARRAYAGG(p.id) FROM oa_prompt p WHERE p.kind='rule' AND p.content IS NOT NULL),JSON_ARRAY()),
    JSON_ARRAY(r.skill)
FROM (
    SELECT -1 AS id,'默认公众号编辑' AS name,-4 AS skill UNION ALL
    SELECT -2,'默认排版',-6 UNION ALL
    SELECT -3,'默认续写',-5 UNION ALL
    SELECT -4,'默认审稿',-7
) r CROSS JOIN oa_model_selection s JOIN oa_model m ON m.id=s.model_id
WHERE @wxcp_seed_ai_roles AND s.id=-1 AND m.provider_id IS NOT NULL;

INSERT INTO oa_ai_role (id,active_agent_id,legacy_seed_done)
SELECT r.id,a.id,a.id IS NOT NULL
FROM (SELECT -1 AS id UNION ALL SELECT -2 UNION ALL SELECT -3 UNION ALL SELECT -4) r
LEFT JOIN oa_ai_agent a ON a.id=r.id-10 WHERE @wxcp_seed_ai_roles;

COMMIT;
