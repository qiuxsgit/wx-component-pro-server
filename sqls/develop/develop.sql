-- develop.sql — wx-component-pro 开发期累积 DDL 脚本
-- 数据库：MySQL 8.0 · 引擎：InnoDB · 字符集：utf8mb4_unicode_ci
-- 约定：所有表主键 BIGINT NOT NULL（有符号，禁止 UNSIGNED；无 AUTO_INCREMENT），由 Redis idgen 在 INSERT 前取号。
-- 约定：负数 id 区间预留给系统预置/特殊语义记录，idgen 只发正数。
-- 约定：禁止使用外键约束，参照完整性与级联删除一律由应用层保证（仅建索引）。
-- 说明：本文件是开发期唯一累积脚本；发布 release 时整体固化为 release/v<version>.sql，再清空进入下一轮。

-- 令牌申请审计流水：回答「谁在什么时候申请了哪个账号的 access_token」。
-- 一行 = 一次申请/取号事件，append-only，无唯一键、不参与幂等。
--
-- [重要] 绝不落 token 值本身，一列都不留。
-- 与 callback_event.payload 的差异要分清：那张表有意存明文凭据是为了支撑**重放**；
-- 审计表没有重放需求，存了就是纯增加泄露面。
--
-- [重要] 刻意不给 caller 建索引。这是张写入远多于读取的表，每条二级索引都摊在每次
-- INSERT 上；而 caller 基数极低（就那么几个下游服务），选择性差。按 caller 筛选时
-- 靠 created_at 索引缩小范围后回表过滤足够。
--
-- [重要] 「哪个账号」只用 target_appid 一列，靠 token_kind 区分归属。服务商令牌没有
-- 授权方概念，那一行填服务商自身 appid —— 于是「按账号查」这一个查询通吃两类令牌，
-- 不必 union。
CREATE TABLE IF NOT EXISTS token_audit (
  id           BIGINT       NOT NULL,
  caller       VARCHAR(64)  NOT NULL DEFAULT '' COMMENT 'X-Caller 头 / 管理员用户名 / system；下游未带头时为 unknown',
  caller_kind  TINYINT      NOT NULL COMMENT '1 下游服务 / 2 管理员 / 3 本服务自身',
  client_ip    VARCHAR(45)  NOT NULL DEFAULT '' COMMENT '45 = IPv6 最长文本长度',
  user_agent   VARCHAR(255) NOT NULL DEFAULT '' COMMENT '下游未带 X-Caller 时的辅助线索',
  token_kind   TINYINT      NOT NULL COMMENT '1 服务商令牌 / 2 授权方令牌',
  target_appid VARCHAR(32)  NOT NULL DEFAULT '' COMMENT '令牌归属账号：授权方 appid，或服务商自身 appid',
  action       TINYINT      NOT NULL COMMENT '1 取用 / 2 人工作废重取 / 3 向微信取号',
  result_code  INT          NOT NULL DEFAULT 0 COMMENT '0 成功；/inner 填 1001-1004；管理端填 HTTP 状态码；-1 结果未知（handler panic）',
  fail_reason  VARCHAR(255) NOT NULL DEFAULT '' COMMENT '已脱敏的失败描述，不含凭据',
  request_id   VARCHAR(64)  NOT NULL DEFAULT '' COMMENT '与访问日志对得上',
  created_at   DATETIME(6)  NOT NULL,
  PRIMARY KEY (id),
  KEY idx_token_audit_created (created_at),
  KEY idx_token_audit_appid_created (target_appid, created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='令牌申请审计流水';

-- ============================================================================
-- 多租户核心模型。设计：docs/superpowers/specs/2026-12-03-multi-tenant-design.md §1
-- ============================================================================

-- 租户侧全局账号。与平台侧 admin_user 是两套身份，互不复用。
-- 一个账号可以属于多个租户，角色记在 tenant_member 上，不在这里。
CREATE TABLE IF NOT EXISTS account (
  id            BIGINT       NOT NULL,
  phone         VARCHAR(20)  NOT NULL COMMENT '中国大陆 11 位手机号，原样存',
  password_hash VARCHAR(128) NOT NULL DEFAULT '' COMMENT 'bcrypt cost 12；空串 = 没设过密码',
  tenant_quota  INT          NULL COMMENT '可自助创建的租户数；NULL = 用 platform_setting 全局值',
  status        TINYINT      NOT NULL DEFAULT 1 COMMENT '1 正常 / 0 停用',
  last_login_at DATETIME(6)  NULL,
  last_login_ip VARCHAR(64)  NOT NULL DEFAULT '',
  created_at    DATETIME(6)  NOT NULL,
  updated_at    DATETIME(6)  NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_account_phone (phone)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='租户侧全局账号';

-- owner_account_id 是「唯一 owner」的依据，与 tenant_member 里 role=1 的那一行在同一事务里维护。
CREATE TABLE IF NOT EXISTS tenant (
  id                 BIGINT      NOT NULL,
  name               VARCHAR(64) NOT NULL,
  owner_account_id   BIGINT      NOT NULL,
  creator_account_id BIGINT      NULL COMMENT 'NULL = 平台代建，不占任何人的创建额度',
  status             TINYINT     NOT NULL DEFAULT 1 COMMENT '1 正常 / 0 停用 / 2 已注销',
  created_at         DATETIME(6) NOT NULL,
  updated_at         DATETIME(6) NOT NULL,
  PRIMARY KEY (id),
  KEY idx_tenant_owner (owner_account_id),
  KEY idx_tenant_creator (creator_account_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='租户';

CREATE TABLE IF NOT EXISTS tenant_member (
  id         BIGINT      NOT NULL,
  tenant_id  BIGINT      NOT NULL,
  account_id BIGINT      NOT NULL,
  role       TINYINT     NOT NULL COMMENT '1 owner / 2 admin / 3 user',
  created_at DATETIME(6) NOT NULL,
  updated_at DATETIME(6) NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_tenant_member (tenant_id, account_id),
  KEY idx_tenant_member_account (account_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='租户成员';

-- 一行一个权限，行存在即拥有。owner 拥有全部权限，不落行。
-- 建租户时按代码里的默认值写入；代码默认值以后变了，不会悄悄改掉已有租户。
CREATE TABLE IF NOT EXISTS tenant_role_permission (
  id             BIGINT      NOT NULL,
  tenant_id      BIGINT      NOT NULL,
  role           TINYINT     NOT NULL COMMENT '2 admin / 3 user',
  permission_key VARCHAR(64) NOT NULL,
  created_at     DATETIME(6) NOT NULL,
  updated_at     DATETIME(6) NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_tenant_role_permission (tenant_id, role, permission_key)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='租户角色权限';

-- 只对 user 角色生效：owner 与 admin 看本租户全部授权方。
CREATE TABLE IF NOT EXISTS member_authorizer (
  id               BIGINT      NOT NULL,
  tenant_id        BIGINT      NOT NULL,
  account_id       BIGINT      NOT NULL,
  authorizer_appid VARCHAR(32) NOT NULL,
  created_at       DATETIME(6) NOT NULL,
  updated_at       DATETIME(6) NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_member_authorizer (tenant_id, account_id, authorizer_appid),
  KEY idx_member_authorizer_appid (authorizer_appid)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='成员可见的授权方';

-- 过期在读取时按 expires_at 判断，不跑定时任务。
CREATE TABLE IF NOT EXISTS tenant_invitation (
  id                 BIGINT      NOT NULL,
  tenant_id          BIGINT      NOT NULL,
  phone              VARCHAR(20) NOT NULL,
  role               TINYINT     NOT NULL COMMENT '2 admin / 3 user',
  inviter_account_id BIGINT      NOT NULL,
  status             TINYINT     NOT NULL DEFAULT 0 COMMENT '0 待处理 / 1 已接受 / 2 已拒绝 / 3 已撤回',
  expires_at         DATETIME(6) NOT NULL,
  created_at         DATETIME(6) NOT NULL,
  updated_at         DATETIME(6) NOT NULL,
  PRIMARY KEY (id),
  KEY idx_tenant_invitation_phone (phone, status),
  KEY idx_tenant_invitation_tenant (tenant_id, status)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='租户成员邀请';

-- 模板列表来自微信接口，本地只记可见性。没有记录的模板按「专用、未分配」处理：
-- 微信侧新出现的模板不会因为忘了设置而被所有租户看到。
CREATE TABLE IF NOT EXISTS template_visibility (
  id          BIGINT      NOT NULL,
  template_id BIGINT      NOT NULL COMMENT '微信代码模板 ID',
  visibility  TINYINT     NOT NULL COMMENT '1 通用 / 2 专用',
  created_at  DATETIME(6) NOT NULL,
  updated_at  DATETIME(6) NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_template_visibility (template_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='代码模板可见性';

CREATE TABLE IF NOT EXISTS template_tenant (
  id          BIGINT      NOT NULL,
  template_id BIGINT      NOT NULL,
  tenant_id   BIGINT      NOT NULL,
  created_at  DATETIME(6) NOT NULL,
  updated_at  DATETIME(6) NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_template_tenant (template_id, tenant_id),
  KEY idx_template_tenant_tenant (tenant_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='专用模板分配';

-- 单行表，预置行 id = -1（负数区间留给系统预置记录）。
-- 与 system_config 分开：那张表存服务商凭据，只允许插入。
CREATE TABLE IF NOT EXISTS platform_setting (
  id                   BIGINT      NOT NULL,
  tenant_quota_default INT         NOT NULL DEFAULT 1 COMMENT '每个账号默认可自助创建的租户数；0 = 只能平台代建',
  sms_daily_limit      INT         NOT NULL DEFAULT 500 COMMENT '全平台每日短信条数上限，兜底短信费',
  created_at           DATETIME(6) NOT NULL,
  updated_at           DATETIME(6) NOT NULL,
  PRIMARY KEY (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='平台设置';

INSERT INTO platform_setting (id, tenant_quota_default, sms_daily_limit, created_at, updated_at)
SELECT -1, 1, 500, NOW(6), NOW(6)
WHERE NOT EXISTS (SELECT 1 FROM platform_setting WHERE id = -1);

-- 写操作审计，append-only，只有 created_at。
-- actor_name 在写入时快照，之后账号改名或停用不影响历史记录。
CREATE TABLE IF NOT EXISTS operation_log (
  id               BIGINT      NOT NULL,
  actor_type       TINYINT     NOT NULL COMMENT '1 平台账号 / 2 租户成员',
  actor_id         BIGINT      NOT NULL,
  actor_name       VARCHAR(64) NOT NULL DEFAULT '' COMMENT '平台用户名，或脱敏手机号 138****0000',
  tenant_id        BIGINT      NULL COMMENT '操作发生时所属租户；平台级操作为 NULL',
  authorizer_appid VARCHAR(32) NOT NULL DEFAULT '',
  action           VARCHAR(64) NOT NULL COMMENT '权限点 key 或固定操作 key',
  detail           JSON        NULL COMMENT 'handler 主动填写的摘要，绝不含密钥、密码、验证码',
  result           TINYINT     NOT NULL COMMENT '1 成功 / 0 失败',
  error_code       INT         NOT NULL DEFAULT 0 COMMENT '失败时为响应的 subCode',
  request_id       VARCHAR(64) NOT NULL DEFAULT '',
  ip               VARCHAR(45) NOT NULL DEFAULT '',
  created_at       DATETIME(6) NOT NULL,
  PRIMARY KEY (id),
  KEY idx_operation_log_tenant (tenant_id, created_at),
  KEY idx_operation_log_actor (actor_type, actor_id, created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='写操作审计';

-- 授权方归属。tenant_bound_at 与 unauthorized_at 比较，判断归属是否已失效（设计 §5.2）。
ALTER TABLE authorizer
  ADD COLUMN tenant_id BIGINT NULL COMMENT '所属租户；NULL = 未归属' AFTER appid;
ALTER TABLE authorizer
  ADD COLUMN tenant_bound_at DATETIME(6) NULL COMMENT '最近一次建立归属的时刻' AFTER tenant_id;
ALTER TABLE authorizer
  ADD KEY idx_authorizer_tenant (tenant_id);

-- 写流水那一刻的归属租户；服务商全局事件恒为 NULL。租户查流水按这一列过滤，
-- 授权方迁走后，新租户看不到旧租户那段时间的明文。
ALTER TABLE callback_event
  ADD COLUMN tenant_id BIGINT NULL COMMENT '写入时授权方的归属租户' AFTER authorizer_appid;
ALTER TABLE callback_event
  ADD KEY idx_callback_tenant_received (tenant_id, received_at);

ALTER TABLE admin_user
  ADD COLUMN status TINYINT NOT NULL DEFAULT 1 COMMENT '1 正常 / 0 停用' AFTER password_hash;

ALTER TABLE authorizer_endpoint
  ADD COLUMN public_only BOOLEAN NOT NULL DEFAULT 0 COMMENT '租户配置只允许公网目标' AFTER enabled;

-- 管理员密码或状态变更后，使旧版本会话永久失效。
ALTER TABLE admin_user ADD COLUMN session_version BIGINT NOT NULL DEFAULT 0 AFTER status;

-- 账号状态变化时使旧租户会话失效，存量会话对应第 0 版。
ALTER TABLE account ADD COLUMN session_version BIGINT NOT NULL DEFAULT 0 AFTER status;
