-- develop.sql — wx-component-pro 开发期累积 DDL 脚本
-- 数据库：MySQL 8.0 · 引擎：InnoDB · 字符集：utf8mb4_unicode_ci
-- 约定：所有表主键 BIGINT NOT NULL（有符号，禁止 UNSIGNED；无 AUTO_INCREMENT），由 Redis idgen 在 INSERT 前取号。
-- 约定：负数 id 区间预留给系统预置/特殊语义记录，idgen 只发正数。
-- 约定：禁止使用外键约束，参照完整性与级联删除一律由应用层保证（仅建索引）。
-- 说明：本文件只放**上次归档之后**新增的 DDL，对存量库整份跑即可。
--       攒够一轮后用 /sql-archive 冻结成 release/v<version>.sql，本文件重置为本占位。
-- 上次归档：v0.0.310（已固化为 release/v0.0.310.sql）。

-- 兼容阶段只建表和预置策略。全部节点升级后，另一次发布执行 scripts/access-key-policies-activate.sql。
CREATE TABLE IF NOT EXISTS access_key_policy_state (
    id BIGINT NOT NULL PRIMARY KEY,
    enabled TINYINT NOT NULL DEFAULT 0 COMMENT '核验并原子切换后为 1'
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

INSERT INTO access_key_policy_state(id)
SELECT -1 WHERE NOT EXISTS (SELECT 1 FROM access_key_policy_state WHERE id=-1);

CREATE TABLE IF NOT EXISTS access_key_policy (
    id BIGINT NOT NULL PRIMARY KEY,
    tenant_id BIGINT NOT NULL COMMENT '-1 为全局系统策略',
    code VARCHAR(64) COLLATE utf8mb4_0900_as_ci NOT NULL,
    name VARCHAR(64) NOT NULL,
    remark VARCHAR(255) NOT NULL DEFAULT '',
    document JSON NOT NULL,
    version INT NOT NULL DEFAULT 1,
    kind VARCHAR(16) NOT NULL COMMENT 'system 和 legacy 只读，custom 可编辑',
    UNIQUE KEY uk_key_policy_code (tenant_id,code)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS access_key_policy_binding (
    id BIGINT NOT NULL PRIMARY KEY,
    key_id BIGINT NOT NULL,
    policy_id BIGINT NOT NULL,
    authorizer_appid VARCHAR(32) COLLATE utf8mb4_0900_bin NOT NULL,
    UNIQUE KEY uk_key_policy_appid (key_id,policy_id,authorizer_appid),
    KEY idx_policy_key (policy_id,key_id),
    KEY idx_policy_appid (authorizer_appid)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

INSERT INTO access_key_policy(id,tenant_id,code,name,remark,document,kind)
SELECT seed.id,-1,seed.code,seed.name,seed.remark,seed.document,'system'
FROM (
    SELECT -1 AS id,'UserIdentity' AS code,'用户身份' AS name,'小程序登录与跨应用身份识别' AS remark,
        '{"Version":"1","Statement":[{"Effect":"Allow","Action":["mp:Code2Session","user:GetUnionID"]}]}' AS document
    UNION ALL SELECT -2,'MessageSend','通知代发','小程序和服务号消息代发',
        '{"Version":"1","Statement":[{"Effect":"Allow","Action":["mp:SendSubscribeMessage","oa:SendSubscribeNotification","oa:SendTemplateMessage"]}]}'
    UNION ALL SELECT -3,'TokenAccess','微信令牌','微信接口直连服务',
        '{"Version":"1","Statement":[{"Effect":"Allow","Action":["wechat:GetAccessToken"]}]}'
    UNION ALL SELECT -4,'MessageTarget','消息跳转目标','服务号消息跳转至指定小程序',
        '{"Version":"1","Statement":[{"Effect":"Allow","Action":["mp:MessageTarget"]}]}'
) AS seed
WHERE NOT EXISTS (SELECT 1 FROM access_key_policy p WHERE p.id=seed.id);
