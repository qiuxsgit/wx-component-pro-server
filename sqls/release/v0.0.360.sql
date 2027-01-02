-- develop.sql — wx-component-pro 开发期累积 DDL 脚本
-- 数据库：MySQL 8.0 · 引擎：InnoDB · 字符集：utf8mb4_unicode_ci
-- 约定：所有表主键 BIGINT NOT NULL（有符号，禁止 UNSIGNED；无 AUTO_INCREMENT），由 Redis idgen 在 INSERT 前取号。
-- 约定：负数 id 区间预留给系统预置/特殊语义记录，idgen 只发正数。
-- 约定：禁止使用外键约束，参照完整性与级联删除一律由应用层保证（仅建索引）。
-- 说明：本文件只放**上次归档之后**新增的 DDL，对存量库整份跑即可。
--       攒够一轮后用 /sql-archive 冻结成 release/v<version>.sql，本文件重置为本占位。
-- 上次归档：v0.0.350（已固化为 release/v0.0.350.sql）。

-- Workspace and platform MCP tools. Keep customized descriptions on replay.
INSERT INTO oa_prompt (id,kind,stage,name,current_version_id,content)
SELECT s.id,s.kind,s.stage,s.name,0,s.content FROM (
    SELECT -96065,'tool','project_mcp','project_list_mp_drafts','按目标小程序 appid 查询可入库的开发草稿，按上传时间倒序。来源 AppID 可与目标不同。核对版本、说明和时间，使用 projects 中匹配的模板项目。只有一个可用项目时可直接选择，多个且用户尚未指定时先问清楚。shared 为真时，入库模板也对其他获授权工作空间可见。'
    UNION ALL
    SELECT -96066,'tool','project_mcp','project_import_and_commit_mp_code','申请将开发草稿入库为普通模板并覆盖目标体验版。传目标 appid、字符串 draft_id、整数 draft_created_at（草稿 create_time）、字符串 project_id、user_version，默认带入草稿版本及 user_desc，可选 ext_json 对象字符串。本人须在工作台确认。用 request_id 查询回执，仅 status 为 committed 时可用返回的 version_id 提审。已入库但提交失败时可用 template_id 重试提交，结果不明不得重试。'
    UNION ALL
    SELECT -96067,'tool','project_mcp','project_direct_commit_mp_code','直接覆盖目标 appid 的体验版，无需网页确认。传可见模板的字符串 template_id 和 user_version，默认沿用所选版本及 user_desc，可选 ext_json 对象字符串。仅 status 为 committed 时可用回执的 version_id 继续提审。结果不明或未记账时停止并核实，不得重试或改提其他版本。'
    UNION ALL
    SELECT -96068,'tool','project_mcp','project_direct_import_and_commit_mp_code','直接将草稿入库并覆盖目标体验版，无需网页确认。传目标 appid、字符串 draft_id、整数 draft_created_at（草稿 create_time）、字符串 project_id 和 user_version，默认带入草稿版本及 user_desc，可选 ext_json 对象字符串。共享项目入库后其他获授权空间也可使用模板。仅 committed 时用返回的 version_id 继续提审。commit_failed 修正后可凭 template_id 提交，其他非成功状态须停止并核实，不重复入库。'
    UNION ALL
    SELECT -96069,'tool','project_mcp','project_direct_submit_mp_audit','直接将目标 appid 的指定体验版提交微信审核，无需网页确认。传字符串 version_id，默认沿用体验版说明，可传 version_desc、feedback_info 及最多五个类目的 item_list。仅用户要求审核通过后自动上线时传 auto_release=true。成功表示已提审，发布结果须另查。冲突或结果不明时停止核实，不自动重试或切换版本。'
    UNION ALL
    SELECT -96070,'tool','project_mcp','project_direct_set_mp_auto_release','直接修改指定在审单的自动发布设置，无需网页确认。传目标 appid、字符串 version_id 和 audit_id、布尔值 auto_release。开启后微信审核通过将自动上线。提审时已设置则无需重复调用。'
) AS s(id,kind,stage,name,content)
LEFT JOIN oa_prompt p ON p.kind='tool' AND p.name=s.name
WHERE p.id IS NULL;
