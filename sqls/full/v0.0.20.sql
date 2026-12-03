-- full/v0.0.20.sql — wx-component-pro 服务端 v0.0.20 完整 schema（新装用；存量库升级用 release/ 下的增量）
-- 生成方式：full/v0.0.10.sql + release/v0.0.20.sql，由 /sql-archive 拼接。
-- [重要] 本文件由归档脚本生成，永不手改。
--
-- v0.0.10.sql — wx-component-pro 服务端 schema 基线（冻结于 2026-09-13）
-- 数据库：MySQL 8.0 · 引擎：InnoDB · 字符集：utf8mb4_unicode_ci
-- 约定：所有表主键 BIGINT NOT NULL（有符号，禁止 UNSIGNED；无 AUTO_INCREMENT），由 Redis idgen 在 INSERT 前取号。
-- 约定：负数 id 区间预留给系统预置/特殊语义记录，idgen 只发正数。
-- 约定：禁止使用外键约束，参照完整性与级联删除一律由应用层保证（仅建索引）。
--
-- [重要] 本文件是**已冻结**脚本，永不修改。新的 DDL 一律追加到 develop/develop.sql。
--
-- 它是本服务的第一份 release 脚本，内容为 2026-09-13 之前累积的全部 schema
-- （8 张表 + callback_event.process_status 的注释补丁），对应 master 上截至
-- 8ed405f「feat(dispatch): 授权方事件下推」的全部 DDL。
--
-- [注意] 本服务此前从未走过发布流程（零 tag、release 目录为空），所以这份基线是
-- **事后补的**，仓库里没有与之对应的 v0.0.10 tag。下次发版前请先确认版本号推导
-- 不会与它撞车——`/server-release` 是从最新 tag 推导版本的。

-- 服务商级单例凭据：verify_ticket / access_token 各一行。
-- 覆盖式写入；ticket 历史排障靠日志，不做流水表。
CREATE TABLE component_secret (
  id              BIGINT       NOT NULL,
  component_appid VARCHAR(32)  NOT NULL COMMENT '防呆：换服务商 appid 后不会读到残留凭据',
  kind            VARCHAR(32)  NOT NULL COMMENT 'verify_ticket | access_token',
  value           VARCHAR(512) NOT NULL,
  expires_at      DATETIME(6)  NULL COMMENT 'access_token 为微信给的过期时刻；ticket 为收到时间 +12h',
  created_at      DATETIME(6)  NOT NULL,
  updated_at      DATETIME(6)  NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_component_secret (component_appid, kind)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='服务商级单例凭据';

-- 回调流水与第二道幂等（Redis SETNX 之外的兜底）。
-- payload 无条件落全量解密内容（含 ticket 等凭据），有意为之：完整流水支撑审计与重放。
CREATE TABLE callback_event (
  id               BIGINT       NOT NULL,
  source           TINYINT      NOT NULL COMMENT '1 服务商全局 / 2 授权方',
  authorizer_appid VARCHAR(32)  NOT NULL DEFAULT '',
  info_type        VARCHAR(64)  NOT NULL DEFAULT '',
  msg_type         VARCHAR(64)  NOT NULL DEFAULT '',
  idempotency_key  VARCHAR(128) NOT NULL,
  raw_encrypted    TEXT         NULL COMMENT '原始密文，支持从验签起点完整重放',
  payload          JSON         NULL COMMENT '解密后全量内容，含凭据，有意为之',
  process_status   TINYINT      NOT NULL DEFAULT 0 COMMENT '0 收到 / 1 成功 / 2 失败 / 3 跳过',
  process_error    VARCHAR(512) NOT NULL DEFAULT '',
  received_at      DATETIME(6)  NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_callback_idem (idempotency_key),
  KEY idx_callback_received (received_at),
  KEY idx_callback_appid_received (authorizer_appid, received_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='回调流水与幂等兜底';

-- 授权方令牌。与 authorizer 账号信息刻意分表：token 每 2 小时刷一次而账号信息几乎不变，
-- 合表会让高频 UPDATE 一直打在宽行上（行锁 + binlog 体积全为几十字节的 token 买单）。
-- refresh_token 为空或无此行 = 需重新授权。
CREATE TABLE authorizer_token (
  id                       BIGINT       NOT NULL,
  authorizer_appid         VARCHAR(32)  NOT NULL,
  access_token             VARCHAR(512) NOT NULL DEFAULT '',
  expires_at               DATETIME(6)  NULL,
  refresh_token            VARCHAR(512) NOT NULL DEFAULT '',
  refresh_token_updated_at DATETIME(6)  NULL,
  created_at               DATETIME(6)  NOT NULL,
  updated_at               DATETIME(6)  NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_authorizer_token_appid (authorizer_appid)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='授权方令牌';

-- 授权方账号信息。与 authorizer_token 分表：账号信息几乎不变，token 每 2 小时刷一次，
-- 合表会让高频 UPDATE 一直打在宽行上。
-- func_ids 与 raw_info 用 JSON：权限集的查询模式只有「按 appid 取全部」，
-- 从没有「按 func_id 反查授权方」；微信的 authorizer_info 字段多且会加，
-- 快照 + 提取高频列比宽表抗改动。
CREATE TABLE authorizer (
  id               BIGINT       NOT NULL,
  appid            VARCHAR(32)  NOT NULL,
  account_type     TINYINT      NOT NULL DEFAULT 0 COMMENT '1 公众号 / 2 小程序',
  nick_name        VARCHAR(128) NOT NULL DEFAULT '',
  head_img         VARCHAR(512) NOT NULL DEFAULT '',
  user_name        VARCHAR(64)  NOT NULL DEFAULT '' COMMENT '授权方原始 ID',
  alias            VARCHAR(64)  NOT NULL DEFAULT '',
  principal_name   VARCHAR(128) NOT NULL DEFAULT '' COMMENT '主体名称',
  service_type     TINYINT      NOT NULL DEFAULT 0,
  verify_type      TINYINT      NOT NULL DEFAULT 0,
  func_ids         JSON         NULL COMMENT '权限集，如 [1,2,4,15]',
  raw_info         JSON         NULL COMMENT 'api_get_authorizer_info 原文快照',
  auth_status      TINYINT      NOT NULL DEFAULT 1 COMMENT '1 已授权 / 0 已取消',
  authorized_at    DATETIME(6)  NULL,
  unauthorized_at  DATETIME(6)  NULL,
  created_at       DATETIME(6)  NOT NULL,
  updated_at       DATETIME(6)  NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_authorizer_appid (appid),
  KEY idx_authorizer_status (auth_status)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='授权方账号信息';

-- 服务商自身配置与初始化标记。单行表（singleton 列 + 唯一键钉死）。
-- [重要] 刻意不复用 component_secret：后者存的是运行时凭据（ticket / access_token，
-- 每 10 分钟到 2 小时轮换一次，updated_at 当健康信号用），本表存的是静态配置
-- （人填一次、几乎不变）。语义与写入频率完全不同，合表会让健康信号失真。
-- 三项密钥为 AES-256-GCM 密文 base64(nonce‖ct‖tag)，主密钥来自 CONFIG_ENCRYPTION_KEY。
-- component_appid 明文：它不是秘密，且对账与日志要用它。
CREATE TABLE system_config (
  id                   BIGINT       NOT NULL,
  singleton            CHAR(1)      NOT NULL DEFAULT 'X' COMMENT '恒为 X，配合唯一键把本表钉成单行',
  component_appid      VARCHAR(32)  NOT NULL DEFAULT '',
  app_secret_enc       VARCHAR(512) NOT NULL DEFAULT '',
  token_enc            VARCHAR(512) NOT NULL DEFAULT '',
  encoding_aes_key_enc VARCHAR(512) NOT NULL DEFAULT '',
  initialized_at       DATETIME(6)  NULL COMMENT '非 NULL 即已完成初始化',
  created_at           DATETIME(6)  NOT NULL,
  updated_at           DATETIME(6)  NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_system_config_singleton (singleton)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='服务商配置与初始化标记';

-- 管理端运维账号。刻意只有一行、无角色、无权限位。
-- [重要] 这不是业务用户体系：业务用户（openid / unionid / 返利用户 / 邀请关系）
-- 一律归下游业务服务，本表只承载「管理这个服务的人」。
-- 一旦出现第二个角色或要给下游签发会话，说明越界了，必须回头重新设计而非加列。
CREATE TABLE admin_user (
  id            BIGINT       NOT NULL,
  username      VARCHAR(64)  NOT NULL,
  password_hash VARCHAR(128) NOT NULL COMMENT 'bcrypt cost 12；明文不落任何地方',
  last_login_at DATETIME(6)  NULL,
  last_login_ip VARCHAR(64)  NOT NULL DEFAULT '',
  created_at    DATETIME(6)  NOT NULL,
  updated_at    DATETIME(6)  NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_admin_user_username (username)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='管理端运维账号';

-- 小程序版本流水。一行 = 一次 commit 产生的「版本尝试」，stage 随流程推进更新。
-- [重要] 体验版必须本地记账：微信提供 POST /wxa/commit 上传代码，但**没有提供把
-- 体验版信息查回来的接口** —— commit 之后版本号、模板 ID、描述微信一概不还。
-- 不落这张表，界面上「体验版」那一格就永远是空的。
-- [重要] 刻意**不加** (authorizer_appid, user_version) 唯一键：微信允许用同一版本号
-- 反复 commit 覆盖体验版，加唯一键会把正常操作打成冲突。
-- 索引用 created_at 而非设计稿里写的 id：主键由 Redis INCR 生成，不保证单调，
-- 工作区规范禁止用 id 表达时间先后（.claude/rules/coding/database.md）。
CREATE TABLE mp_version (
  id               BIGINT        NOT NULL,
  authorizer_appid VARCHAR(32)   NOT NULL,
  template_id      BIGINT        NOT NULL DEFAULT 0 COMMENT 'commit 时用的代码模板库模板 ID',
  user_version     VARCHAR(64)   NOT NULL DEFAULT '',
  user_desc        VARCHAR(512)  NOT NULL DEFAULT '',
  ext_json         TEXT          NULL COMMENT 'commit 时的 ext_json 入参快照',
  stage            VARCHAR(16)   NOT NULL COMMENT 'committed/auditing/audit_ok/audit_fail/released/superseded',
  audit_id         BIGINT        NOT NULL DEFAULT 0 COMMENT '微信审核单号，0 表示未提审',
  audit_reason     TEXT          NULL COMMENT '驳回原因，来自 weapp_audit_fail 事件',
  audit_screenshot VARCHAR(1024) NOT NULL DEFAULT '' COMMENT '驳回截图 media_id，微信用 | 分隔',
  note             VARCHAR(512)  NOT NULL DEFAULT '' COMMENT '人可读备注，例如「由 1.5.0 回退而来」',
  committed_at     DATETIME(6)   NULL,
  audited_at       DATETIME(6)   NULL,
  released_at      DATETIME(6)   NULL,
  created_at       DATETIME(6)   NOT NULL,
  updated_at       DATETIME(6)   NOT NULL,
  PRIMARY KEY (id),
  KEY idx_mp_version_appid (authorizer_appid, created_at),
  KEY idx_mp_version_audit (authorizer_appid, audit_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='小程序版本流水';

-- 授权方事件下推配置。**严格逐授权方配，没有全局默认**：没配 = 不转发
-- （流水标 process_status=3 skipped 并在 process_error 写明理由）。
-- 代价是新商户授权后要人工补一条配置，用「筛 status=3 + 未配置」的可观测性兜住。
-- [重要] 刻意单开一张表而不是往 authorizer 加列：那张表的写入已被收窄成
-- SaveProfile / SetAuthStatus 两个窄方法，加列就得开第三个写口；且下推配置与账号信息
-- 的生命周期完全无关（一个由人配置，一个由微信推送驱动）。
-- 保留 enabled：下游维护窗口需要临时停推而不丢配置——删配置会连带删掉密钥，
-- 下游得重新配一遍。一列换掉一次真实的运维尴尬。
-- secret_enc 与 system_config 的三项密钥同一套加密（AES-256-GCM，主密钥 CONFIG_ENCRYPTION_KEY），
-- 但语义相反：它由**本服务生成、签发给下游**，不是微信凭据，故允许在生成的那一次响应里出明文。
CREATE TABLE authorizer_endpoint (
  id               BIGINT       NOT NULL,
  authorizer_appid VARCHAR(32)  NOT NULL,
  url              VARCHAR(512) NOT NULL,
  secret_enc       VARCHAR(512) NOT NULL COMMENT 'HMAC-SHA256 共享密钥，AES-256-GCM 密文',
  enabled          TINYINT      NOT NULL DEFAULT 1,
  created_at       DATETIME(6)  NOT NULL,
  updated_at       DATETIME(6)  NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_authorizer_endpoint_appid (authorizer_appid)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='授权方事件下推配置';

-- ---------------------------------------------------------------------------
-- 存量库补丁：上面的 CREATE TABLE 只对新库生效，已经建过表的库要靠下面这段跟上。
-- 纯 MODIFY COLUMN 改注释，无数据影响，可重复执行。
-- ---------------------------------------------------------------------------

-- process_status 新增 3 skipped，语义「已落库，明确决定不处理」。
-- 它解决的是一个既有瑕疵：「未注册处理器」的报文原先永远停在 0 received，
-- 与「刚收到还没处理完」混在一起，管理端筛不出来。
ALTER TABLE callback_event MODIFY COLUMN process_status TINYINT NOT NULL DEFAULT 0
  COMMENT '0 收到 / 1 成功 / 2 失败 / 3 跳过';

-- ===== v0.0.20 增量（release/v0.0.20.sql）=====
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
