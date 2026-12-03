-- full/v0.0.10.sql — wx-component-pro 服务端 v0.0.10 完整 schema（新装用；存量库升级用 release/ 下的增量）
-- 生成方式：首个基线，等同 release/v0.0.10.sql。之后每个版本 = 上一版完整脚本 + 本版增量，由 /sql-archive 拼接。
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
