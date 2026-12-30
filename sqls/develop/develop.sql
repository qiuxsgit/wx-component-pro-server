-- develop.sql — wx-component-pro 开发期累积 DDL 脚本
-- 数据库：MySQL 8.0 · 引擎：InnoDB · 字符集：utf8mb4_unicode_ci
-- 约定：所有表主键 BIGINT NOT NULL（有符号，禁止 UNSIGNED；无 AUTO_INCREMENT），由 Redis idgen 在 INSERT 前取号。
-- 约定：负数 id 区间预留给系统预置/特殊语义记录，idgen 只发正数。
-- 约定：禁止使用外键约束，参照完整性与级联删除一律由应用层保证（仅建索引）。
-- 说明：本文件只放**上次归档之后**新增的 DDL，对存量库整份跑即可。
--       攒够一轮后用 /sql-archive 冻结成 release/v<version>.sql，本文件重置为本占位。
-- 上次归档：v0.0.220（已固化为 release/v0.0.220.sql）。

-- Workspace and platform MCP tools. Preserve edited descriptions on replay.
INSERT INTO oa_prompt (id,kind,stage,name,current_version_id,content)
SELECT s.id,s.kind,s.stage,s.name,0,s.content FROM (
    SELECT -97038,'tool','mcp','mcp_decrypt_callback_event','按回调流水的字符串 id 只读解码单条微信回调。decoded 返回脱敏后的事件类型、状态码和可用的标识尾号，process_error 返回安全的处理错误。decode_status 为 ok、unavailable 或 invalid。仅用于排查，不重放、不修改申请，不返回凭据、消息正文或完整原文。'
) AS s(id,kind,stage,name,content)
LEFT JOIN oa_prompt p ON p.kind='tool' AND p.name=s.name
WHERE p.id IS NULL;
