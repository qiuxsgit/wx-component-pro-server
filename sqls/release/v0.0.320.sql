-- develop.sql — wx-component-pro 开发期累积 DDL 脚本
-- 数据库：MySQL 8.0 · 引擎：InnoDB · 字符集：utf8mb4_unicode_ci
-- 约定：所有表主键 BIGINT NOT NULL（有符号，禁止 UNSIGNED；无 AUTO_INCREMENT），由 Redis idgen 在 INSERT 前取号。
-- 约定：负数 id 区间预留给系统预置/特殊语义记录，idgen 只发正数。
-- 约定：禁止使用外键约束，参照完整性与级联删除一律由应用层保证（仅建索引）。
-- 说明：本文件只放**上次归档之后**新增的 DDL，对存量库整份跑即可。
--       攒够一轮后用 /sql-archive 冻结成 release/v<version>.sql，本文件重置为本占位。
-- 上次归档：v0.0.310（已固化为 release/v0.0.310.sql）。

-- 无流量窗口发布。admin-cli 在本版增量成功后迁移并核对旧授权，再启用策略。
-- Activate access key policies.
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

-- Workspace and platform MCP tools. Preserve edited key policy descriptions on replay.
INSERT INTO oa_prompt (id,kind,stage,name,current_version_id,content)
SELECT s.id,s.kind,s.stage,s.name,0,s.content FROM (
    SELECT -96058,'tool','project_mcp','project_list_key_policies','列出工作空间可用的访问密钥策略和操作目录，无需参数。items 包含策略代码 code、名称、备注、版本和策略正文。kind 为 custom 时可修改，system 和 legacy 只读，legacy 不可新增绑定。actions 列出操作及适用账号类型。策略代码精确匹配。'
    UNION ALL
    SELECT -96059,'tool','project_mcp','project_list_access_keys','列出在授权微信账号范围内有绑定的访问密钥，无需参数。items 仅含可见的密钥资料、版本、策略绑定和账号权限，不含凭据。只看到部分绑定时，不可推断其他账号的授权情况。'
    UNION ALL
    SELECT -96060,'tool','project_mcp','project_get_key_permissions','传入字符串 key_id 查询访问密钥在可见账号上的实际权限。bindings 按策略代码列出可见 AppID。accounts 中 allowed 为当前可用操作，denied_by 按操作列出显式拒绝来源，unavailable 为当前条件不满足的操作。显式拒绝优先。'
    UNION ALL
    SELECT -96061,'tool','project_mcp','project_preview_key_change','只读预览访问密钥授权变化。按 patch_key_bindings 的格式传字符串 key_id、正整数 version 和 add、remove 两个数组，各项含 policy_code 和 appids。也可预览自定义策略修改，传 code、正整数 version、name、document 和可选 remark。document 使用 Version 为字符串 1 的策略正文，Statement 数组每项含 Effect（Allow 或 Deny）和 Action 操作代码数组。两组参数不可混用。keys 按可见账号列出新增、移除和恢复的操作。confirmation_required 为真时，提交后需本人确认。预览不保存，不要传回 preview_version。'
    UNION ALL
    SELECT -96062,'tool','project_mcp','project_create_key_policy','创建工作空间自定义访问密钥策略，传唯一代码 code、名称 name、策略正文 document 和可选备注 remark。代码创建后不可改。document 的 Version 为字符串 1，Statement 为非空数组，每项含 Effect（Allow 或 Deny）和非空的 Action 操作代码数组。可用操作见 list_key_policies。创建不会绑定密钥。'
    UNION ALL
    SELECT -96063,'tool','project_mcp','project_update_key_policy','按精确代码 code 修改自定义访问密钥策略。传当前正整数 version、名称 name、完整策略正文 document 和可选备注 remark，省略备注会清空。document 的 Version 为字符串 1，Statement 数组每项含 Effect（Allow 或 Deny）和 Action 操作代码数组。必须有权管理所有关联账号。已绑定的策略需本人打开 confirm_url 确认，用 request_id 查询 get_mcp_operation_result。'
    UNION ALL
    SELECT -96064,'tool','project_mcp','project_patch_key_bindings','按账号增删访问密钥策略绑定。传字符串 key_id、当前正整数 version、add 和 remove 两个数组。数组项含精确策略代码 policy_code 和非空字符串数组 appids。无新增或移除时对应数组传空数组，至少变更一项。未提交的绑定原样保留。仅使用授权范围内的账号。新增令牌权限或恢复权限时需本人打开 confirm_url 确认，用 request_id 查询 get_mcp_operation_result。'
) AS s(id,kind,stage,name,content)
LEFT JOIN oa_prompt p ON p.kind='tool' AND p.name=s.name
WHERE p.id IS NULL;
