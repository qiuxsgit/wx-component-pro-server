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

CREATE TABLE IF NOT EXISTS mp_union_identity (
  id BIGINT NOT NULL,
  tenant_id BIGINT NOT NULL,
  appid VARCHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  ownership VARCHAR(32) NOT NULL,
  binding_id BIGINT NOT NULL,
  open_appid VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  openid VARBINARY(128) NOT NULL,
  unionid VARBINARY(128) NOT NULL,
  conflict TINYINT NOT NULL DEFAULT 0,
  created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  updated_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6) ON UPDATE CURRENT_TIMESTAMP(6),
  PRIMARY KEY (id),
  UNIQUE KEY uk_mp_union_identity (binding_id,openid)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- 账号同一时间只有一份在办申请（包括草稿）。终态释放 active_appid，清除敏感快照与引用。
CREATE TABLE IF NOT EXISTS mp_filing_application (
  id BIGINT NOT NULL,
  tenant_id BIGINT NOT NULL,
  appid VARCHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  ownership VARCHAR(32) NOT NULL COMMENT 'tenant_bound_at UnixMicro',
  active_appid VARCHAR(32) CHARACTER SET ascii COLLATE ascii_bin NULL,
  kind VARCHAR(24) NOT NULL,
  state VARCHAR(32) NOT NULL DEFAULT 'draft',
  step TINYINT NOT NULL DEFAULT 1,
  revision BIGINT NOT NULL DEFAULT 1,
  snapshot_enc MEDIUMTEXT NULL COMMENT '加密表单、微信材料标识、核验及支付链接',
  material_refs JSON NULL COMMENT '资料位到资料 ID 的映射',
  sending TINYINT NOT NULL DEFAULT 0 COMMENT '占用本申请引用的全部资料，发送期间不允许改引用或删除',
  task_id VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT '',
  verify_task_id VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT '',
  procedure_id VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT '',
  order_id VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT '',
  reason VARCHAR(512) NOT NULL DEFAULT '' COMMENT '仅脱敏结果或平台核实依据',
  updated_by VARCHAR(128) NOT NULL DEFAULT '',
  actor_id BIGINT NOT NULL DEFAULT 0,
  platform TINYINT NOT NULL DEFAULT 0,
  created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  updated_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  PRIMARY KEY (id),
  UNIQUE KEY uk_filing_active (active_appid),
  KEY idx_filing_history (tenant_id,appid,ownership,updated_at),
  KEY idx_filing_task (appid,task_id),
  KEY idx_filing_verify (appid,verify_task_id),
  KEY idx_filing_procedure (appid,procedure_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS mp_filing_material (
  id BIGINT NOT NULL,
  tenant_id BIGINT NOT NULL,
  category VARCHAR(32) NOT NULL COMMENT 'subject、person、file',
  purpose VARCHAR(64) NOT NULL,
  file_id BIGINT NULL,
  source_id BIGINT NULL COMMENT '来源申请',
  source_slot VARCHAR(64) NOT NULL DEFAULT '',
  source_revision BIGINT NOT NULL DEFAULT 0,
  content_enc MEDIUMTEXT NULL COMMENT '加密资料及原件元数据',
  state VARCHAR(24) NOT NULL DEFAULT 'active' COMMENT 'active、deleting、deleted',
  actor_id BIGINT NOT NULL DEFAULT 0,
  platform TINYINT NOT NULL DEFAULT 0,
  created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  updated_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  PRIMARY KEY (id),
  UNIQUE KEY uk_filing_file (tenant_id,category,file_id),
  UNIQUE KEY uk_filing_source (tenant_id,source_id,source_slot,source_revision),
  KEY idx_filing_material_list (tenant_id,state,category,updated_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

ALTER TABLE tenant_access_key
  ADD COLUMN allow_unionid TINYINT(1) NOT NULL DEFAULT 0 COMMENT '允许查询已选微信账号的 UnionID';

INSERT INTO system_config (id, singleton, config_key, config_value, remark, created_at, updated_at)
SELECT -17, NULL, 'mp_filing_phone', '', '小程序认证与备案的服务商联系电话', NOW(6), NOW(6)
WHERE NOT EXISTS (SELECT 1 FROM system_config WHERE config_key='mp_filing_phone');
