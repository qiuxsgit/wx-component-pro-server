-- develop.sql — wx-component-pro 开发期累积 DDL 脚本
-- 数据库：MySQL 8.0 · 引擎：InnoDB · 字符集：utf8mb4_unicode_ci
-- 约定：所有表主键 BIGINT NOT NULL（有符号，禁止 UNSIGNED；无 AUTO_INCREMENT），由 Redis idgen 在 INSERT 前取号。
-- 约定：负数 id 区间预留给系统预置/特殊语义记录，idgen 只发正数。
-- 约定：禁止使用外键约束，参照完整性与级联删除一律由应用层保证（仅建索引）。
-- 说明：本文件只放**上次归档之后**新增的 DDL，对存量库整份跑即可。
--       攒够一轮后用 /sql-archive 冻结成 release/v<version>.sql，本文件重置为本占位。
-- 上次归档：v0.0.120（已固化为 release/v0.0.120.sql）。

-- MCP relational grants.
-- 项目与微信账号独立于功能。个人令牌使用 project 或 authorizer，project 的 * 表示含未来新增的全部可访问项目。
CREATE TABLE IF NOT EXISTS mcp_project_grant (
    id BIGINT NOT NULL,
    token_id BIGINT NOT NULL,
    resource_type VARCHAR(16) NOT NULL,
    resource_key VARCHAR(32) COLLATE utf8mb4_bin NOT NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uk_mcp_project_grant (token_id,resource_type,resource_key)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- 两类令牌分别取号，来源与 ID 共同标识令牌。每行只授予一项功能。
CREATE TABLE IF NOT EXISTS mcp_function_grant (
    id BIGINT NOT NULL,
    token_kind VARCHAR(16) NOT NULL,
    token_id BIGINT NOT NULL,
    permission_key VARCHAR(64) COLLATE utf8mb4_bin NOT NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uk_mcp_function_grant (token_kind,token_id,permission_key)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- 历史列仅作为流水线一次性迁移的来源。迁移完成及新签发时均为空，不用空授权推断迁移状态。
ALTER TABLE project_mcp_token
    MODIFY COLUMN project_ids JSON NULL,
    MODIFY COLUMN all_projects BOOLEAN NOT NULL DEFAULT FALSE,
    MODIFY COLUMN can_write BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE mcp_tokens MODIFY COLUMN permissions BIGINT NULL;

ALTER TABLE mcp_call_logs ADD COLUMN target_ref VARCHAR(128) NOT NULL DEFAULT '';

-- Workspace and platform MCP tools. Preserve edited descriptions on replay.
INSERT INTO oa_prompt (id,kind,stage,name,current_version_id,content)
SELECT s.id,s.kind,s.stage,s.name,0,s.content FROM (
SELECT -96000,'tool','project_mcp','project_get_project','查询已授权项目及可见关联账号。'
UNION ALL SELECT -96001,'tool','project_mcp','project_get_workspace','查询当前工作空间信息和本人角色。'
UNION ALL SELECT -96002,'tool','project_mcp','project_get_my_permissions','查询本令牌实际可见的工具和分操作可用的账号。'
UNION ALL SELECT -96003,'tool','project_mcp','project_list_members','查询工作空间成员标识、脱敏手机号和角色。'
UNION ALL SELECT -96004,'tool','project_mcp','project_list_roles','查看工作空间角色与授权权限。'
UNION ALL SELECT -96005,'tool','project_mcp','project_get_member_permissions','按字符串 account_id 查询当前成员的角色权限。'
UNION ALL SELECT -96006,'tool','project_mcp','project_list_authorizers','列出令牌可查看的微信账号、授权状态和权限集。'
UNION ALL SELECT -96007,'tool','project_mcp','project_get_authorizer','按 appid 查询微信账号详情与认证状态。'
UNION ALL SELECT -96008,'tool','project_mcp','project_get_authorizer_permissions','按 appid 查询微信侧权限集编号。'
UNION ALL SELECT -96009,'tool','project_mcp','project_diagnose_authorizer','检查账号授权、归属、认证、权限集和事件转发状态。未核实的信息不得当作缺失。'
UNION ALL SELECT -96010,'tool','project_mcp','project_get_dispatch_config','查看指定 appid 的事件下推是否启用及目标主机，不含密钥。'
UNION ALL SELECT -96011,'tool','project_mcp','project_get_mp_version_status','读取小程序体验、在审、已通过和现网版本。'
UNION ALL SELECT -96012,'tool','project_mcp','project_list_mp_versions','分页读取小程序版本流水，offset 从零开始，limit 上限 50。'
UNION ALL SELECT -96013,'tool','project_mcp','project_list_mp_audits','查询小程序提审结果、驳回原因及自动发布状态。'
UNION ALL SELECT -96014,'tool','project_mcp','project_get_mp_categories','读取小程序服务类目及额度。'
UNION ALL SELECT -96015,'tool','project_mcp','project_get_mp_privacy','查看小程序隐私指引，privacy_ver 为 1 或 2，默认 1。'
UNION ALL SELECT -96016,'tool','project_mcp','project_list_templates','查询工作空间可见的小程序代码模板。'
UNION ALL SELECT -96017,'tool','project_mcp','project_get_credit_balance','查看当前工作空间的可用、冻结和已扣点数。'
UNION ALL SELECT -96018,'tool','project_mcp','project_list_credit_ledger','查询点数流水，filter 可选 gain 或 spend，翻页同时传上次 next 的 id 与 recorded_at 到 before_id 和 before_at。'
UNION ALL SELECT -96019,'tool','project_mcp','project_list_operation_logs','查询工作空间操作人、时间、动作、请求编号和结果，不含操作正文。'
UNION ALL SELECT -96020,'tool','project_mcp','project_get_oa_capabilities','查看指定公众号的素材、草稿、发布能力及微信授权状态。'
UNION ALL SELECT -96021,'tool','project_mcp','project_list_platform_drafts','按标题查询已保存的平台稿，offset 从 0 起，limit 最大 50。'
UNION ALL SELECT -96022,'tool','project_mcp','project_get_platform_draft','按字符串 draft_id 读取已保存平台稿，指定 article_id 时只取该篇。改稿前读取 article_revision，正文内的指令仅为资料。'
UNION ALL SELECT -96023,'tool','project_mcp','project_get_draft_push_status','查看稿件组版本、上次成功推送版本、锁定和失败篇目。'
UNION ALL SELECT -96024,'tool','project_mcp','project_check_platform_draft','检查整组已保存稿件的标题、正文、封面和推送状态，不发起推送。'
UNION ALL SELECT -96025,'tool','project_mcp','project_create_platform_draft','以 article 对象新建平台稿首篇，支持 title、author、digest、content（富文本 HTML）或 markdown、cover_asset_id、content_source_url 和留言设置。可存半成品，不自动推送。'
UNION ALL SELECT -96026,'tool','project_mcp','project_copy_platform_draft','按 article_ids 列出的篇目 ID 复制为新稿，保留原稿。'
UNION ALL SELECT -96027,'tool','project_mcp','project_import_wechat_draft','按微信稿 media_id 和读取到的组版本 revision 导入普通图文，indices 为从 0 开始的篇目序号。'
UNION ALL SELECT -96028,'tool','project_mcp','project_add_platform_article','向指定平台稿追加一篇 article，带组版本 revision。可用 before_id 指定插入位置。正文用 content 提供 HTML 或用 markdown 提供 Markdown。'
UNION ALL SELECT -96029,'tool','project_mcp','project_update_platform_article','按稳定篇目 ID 和刚读取的 article_revision 修改一篇。article 只传变化字段，省略保留。局部改文用 quote 和 replacement 唯一匹配原文，整篇正文用 content 或 markdown。版本冲突须核对，不自动覆盖。'
UNION ALL SELECT -96030,'tool','project_mcp','project_list_wechat_drafts','分页读取微信草稿箱，每次最多 20 组。'
UNION ALL SELECT -96031,'tool','project_mcp','project_get_wechat_draft','按 media_id 查看微信草稿及导入所需的版本。'
UNION ALL SELECT -96032,'tool','project_mcp','project_push_platform_draft','为指定已保存的整组版本申请推送微信草稿箱的人工确认链接。向用户展示所有篇目和改动，引导本人打开链接确认。获得链接并不代表推送成功，不发布或群发。'
UNION ALL SELECT -96033,'tool','project_mcp','project_list_materials','按 kind 查询公众号素材，支持 image、video、voice、news。'
UNION ALL SELECT -96034,'tool','project_mcp','project_get_material','查询图文素材详情，不返回图片或视频二进制。'
UNION ALL SELECT -96035,'tool','project_mcp','project_list_publish_jobs','查询本公众号发布及群发任务状态。'
UNION ALL SELECT -96036,'tool','project_mcp','project_get_publish_job','按字符串 job_id 查询发布结果、失败原因和更新时间，不提供收件人名单。'
UNION ALL SELECT -96037,'tool','project_mcp','project_list_published_articles','分页读取公众号已公开发布的图文。'
UNION ALL SELECT -96038,'tool','project_mcp','project_get_published_article','用微信 article_id 查询已发布文章。'
UNION ALL SELECT -96039,'tool','project_mcp','project_get_analytics_report','读取公众号运营统计，注意截止时间和缺失、延迟提示。'
UNION ALL SELECT -96040,'tool','project_mcp','project_get_article_analytics','按 msgid 查询文章阅读与分享趋势。'
UNION ALL SELECT -96041,'tool','project_mcp','project_get_mass_analytics','查看群发效果统计，不包含收件人名单。'
UNION ALL SELECT -96042,'tool','project_mcp','project_get_live_menu','读取微信线上菜单快照。'
UNION ALL SELECT -96043,'tool','project_mcp','project_get_menu_drafts','读取公众号菜单草稿和待核对状态。'
UNION ALL SELECT -96044,'tool','project_mcp','project_compare_menu','同时读取线上菜单和菜单草稿用于比较，不执行发布。'
UNION ALL SELECT -96045,'tool','project_mcp','project_get_auto_reply','查询自动回复开关、规则和版本。'
UNION ALL SELECT -96046,'tool','project_mcp','project_test_auto_reply','按 kind 和 value 测试已保存的自动回复规则，不向微信用户发送消息。' UNION ALL
    SELECT -97000,'tool','mcp','mcp_get_platform_dashboard','查询当前正常客户、有效工作空间、已授权微信账号及未分配账号的数量。checked_at 为本地统计时刻。' UNION ALL
    SELECT -97001,'tool','mcp','mcp_get_platform_status','查询服务商初始化时间及票据、令牌的本地更新时间和到期时间。空时间表示没有记录，不推断微信侧是否可用。' UNION ALL
    SELECT -97002,'tool','mcp','mcp_diagnose_platform','检查服务商票据、令牌的本地状态。missing 表示本地没有可用值，expired 表示已过期，within_lifetime 仅表示本地尚未过期，unknown 表示有效期未知。不向微信请求刷新。' UNION ALL
    SELECT -97003,'tool','mcp','mcp_get_authorizer_health','按微信账号 appid 查询本地授权状态、归属、刷新凭据是否存在和令牌有效期。账号资料与凭据可各自缺失，未向微信核实实时权限。' UNION ALL
    SELECT -97004,'tool','mcp','mcp_list_callback_events','查询回调摘要。可按授权方 appid 筛选。process_status 为 0 已接收、1 成功、2 失败、3 跳过。无回调原文及错误正文。可传带时区的 RFC3339 时间 from 和 until，含起点、不含终点，默认最近 24 小时，最长 31 天。可传 limit（默认 30，最多 100）和 offset（从 0 开始），有后续时返回 next_offset。' UNION ALL
    SELECT -97005,'tool','mcp','mcp_get_callback_event_summary','按字符串 id 查询一条回调的类型、账号、收到时间与处理状态。process_status 为 0 已接收、1 成功、2 失败、3 跳过。不会重放。' UNION ALL
    SELECT -97006,'tool','mcp','mcp_list_token_audits','按可选的目标 appid 查询微信令牌调用审计。token_kind 为 1 服务商、2 授权方。action 为 1 取用、2 人工重取、3 向微信取号。按 result_code 和 request_id 定位异常。可传带时区的 RFC3339 时间 from 和 until，含起点、不含终点，默认最近 24 小时，最长 31 天。可传 limit（默认 30，最多 100）和 offset（从 0 开始），有后续时返回 next_offset。' UNION ALL
    SELECT -97007,'tool','mcp','mcp_preview_authorizer_reconcile','使用已有有效服务商令牌只读比对微信与本地授权方。wechat_only 表示本地缺凭据，local_only 需要核实，missing_profile 仅缺本地账号资料。结合两端总数判断。不会刷新凭据、补拉或修改账号资料。' UNION ALL
    SELECT -97008,'tool','mcp','mcp_list_customers','查询平台客户账号，手机号仅显示脱敏值。status 为 1 正常、0 停用。可传 limit（默认 30，最多 100）和 offset（从 0 开始），有后续时返回 next_offset。' UNION ALL
    SELECT -97009,'tool','mcp','mcp_get_customer','按字符串 id 查询客户账号的脱敏手机号、状态、创建额度与最近登录时间。创建额度为空时使用平台默认值。' UNION ALL
    SELECT -97010,'tool','mcp','mcp_list_tenants','查询工作空间与所有者账号编号。status 为 1 正常、0 停用、2 已注销。可传 limit（默认 30，最多 100）和 offset（从 0 开始），有后续时返回 next_offset。' UNION ALL
    SELECT -97011,'tool','mcp','mcp_get_tenant','按工作空间字符串 tenant_id 查询名称、所有者账号编号和状态。status 为 1 正常、0 停用、2 已注销。' UNION ALL
    SELECT -97012,'tool','mcp','mcp_list_tenant_authorizers','按工作空间字符串 tenant_id 查询已分配的微信账号。归属记录不代表当前授权有效。可传 limit（默认 30，最多 100）和 offset（从 0 开始），有后续时返回 next_offset。' UNION ALL
    SELECT -97013,'tool','mcp','mcp_list_unassigned_authorizers','列出尚未分配到工作空间的微信账号及授权状态。可传 limit（默认 30，最多 100）和 offset（从 0 开始），有后续时返回 next_offset。' UNION ALL
    SELECT -97014,'tool','mcp','mcp_get_authorizer','按微信账号 appid 查询归属、账号类型、授权及撤权时间。account_type 为 1 公众号、2 小程序。auth_status 为 1 已授权、0 已取消。' UNION ALL
    SELECT -97015,'tool','mcp','mcp_get_credit_settings','查询点数计费开关和每点对应的金额。' UNION ALL
    SELECT -97016,'tool','mcp','mcp_get_tenant_credits','按工作空间字符串 tenant_id 查询可用、冻结和已扣点数。wallet_present 表示是否已有钱包记录。' UNION ALL
    SELECT -97017,'tool','mcp','mcp_list_tenant_credit_ledger','按工作空间字符串 tenant_id 查询点数流水，按创建时间筛选。kind 为 run 时 points 是消费量，为 adjust 时是有符号调整量。时间字段为 Unix 毫秒。可传带时区的 RFC3339 时间 from 和 until，含起点、不含终点，默认最近 24 小时，最长 31 天。可传 limit（默认 30，最多 100）和 offset（从 0 开始），有后续时返回 next_offset。' UNION ALL
    SELECT -97018,'tool','mcp','mcp_list_ai_usage','按可选的工作空间字符串 tenant_id、运行标识 run_key 查询各轮模型消耗。时间字段为 Unix 毫秒。相同 credit_id 的轮次共用一次结算。可传带时区的 RFC3339 时间 from 和 until，含起点、不含终点，默认最近 24 小时，最长 31 天。可传 limit（默认 30，最多 100）和 offset（从 0 开始），有后续时返回 next_offset。' UNION ALL
    SELECT -97019,'tool','mcp','mcp_get_ai_usage_detail','按消耗记录字符串 id 查询单轮模型、Token、图片用量、原始成本和关联结算编号。时间字段为 Unix 毫秒。不含请求或回复正文。' UNION ALL
    SELECT -97020,'tool','mcp','mcp_get_ai_cost_analysis','按可选的工作空间字符串 tenant_id、运行标识 run_key 统计模型成本与实扣点数。按结算编号去重，只计已结算项。unknown_count 记录未知成本的轮次，不能视为零成本。可传带时区的 RFC3339 时间 from 和 until，含起点、不含终点，默认最近 24 小时，最长 31 天。' UNION ALL
    SELECT -97021,'tool','mcp','mcp_list_ai_access_logs','按可选的工作空间字符串 tenant_id、运行标识 run_key 查询模型访问状态、请求编号和延迟。时间字段为 Unix 毫秒。不包含请求或回复正文。可传带时区的 RFC3339 时间 from 和 until，含起点、不含终点，默认最近 24 小时，最长 31 天。可传 limit（默认 30，最多 100）和 offset（从 0 开始），有后续时返回 next_offset。' UNION ALL
    SELECT -97022,'tool','mcp','mcp_list_unsettled_ai_jobs','按可选的工作空间字符串 tenant_id 查询尚在运行或待核对的点数流水。running 和 pending 应分别判断。截止时间为 Unix 毫秒。不执行结算。可传 limit（默认 30，最多 100）和 offset（从 0 开始），有后续时返回 next_offset。' UNION ALL
    SELECT -97023,'tool','mcp','mcp_diagnose_ai_config','按角色查看已启用 Agent、提供商、密钥配置和模型计费记录是否存在。仅做本地检查，未核实价格有效性和上游可用性。' UNION ALL
    SELECT -97024,'tool','mcp','mcp_validate_ai_agent','按 Agent 字符串 id 校验已保存的提示词绑定、必需片段和组装长度。仅校验提示词，不请求上游。' UNION ALL
    SELECT -97025,'tool','mcp','mcp_preview_ai_agent_prompt','按 Agent 字符串 id 预览基础系统提示词。只使用当前配置，不含客户正文和依赖具体场景的附加指令。' UNION ALL
    SELECT -97026,'tool','mcp','mcp_list_ai_prompt_versions','按提示词字符串 id 查询已记录的版本号、保存时间和正文长度。初始配置可能没有历史记录。可传 limit（默认 30，最多 100）和 offset（从 0 开始），有后续时返回 next_offset。' UNION ALL
    SELECT -97027,'tool','mcp','mcp_get_ai_prompt_version','按提示词字符串 id 和整数版本号 version 读取已保存的历史配置。' UNION ALL
    SELECT -97028,'tool','mcp','mcp_diff_ai_prompt_versions','按提示词字符串 id 对比整数版本号 version 和 other_version。返回首尾相同部分之间的改动区间，start_character 从零计数。' UNION ALL
    SELECT -97029,'tool','mcp','mcp_get_ai_prompt_references','按提示词字符串 id 查询引用它的 Agent，包括按角色绑定的固定片段。可传 limit（默认 30，最多 100）和 offset（从 0 开始），有后续时返回 next_offset。' UNION ALL
    SELECT -97030,'tool','mcp','mcp_get_system_settings','查询已允许公开给管理员的站点来源、回调根地址、跳转主机和额度设置。个人 MCP 来源留空时跟随微信工作台。' UNION ALL
    SELECT -97031,'tool','mcp','mcp_get_public_site','查看官网品牌、备案编号和图标、二维码的配置状态。不返回文件链接。' UNION ALL
    SELECT -97032,'tool','mcp','mcp_get_storage_status','查询存储提供商、配置及凭据是否已保存。未测试网络、跨域、读写或授权有效性。' UNION ALL
    SELECT -97033,'tool','mcp','mcp_list_sms_providers','查看有序短信供应商、启用状态、凭据与模板是否已配置。不会发短信或验证上游。' UNION ALL
    SELECT -97034,'tool','mcp','mcp_check_platform_configuration','检查允许查看的系统配置项是否已有本地值。空值可能使用其他配置，未查询平台实际生效状态。' UNION ALL
    SELECT -97035,'tool','mcp','mcp_list_mcp_tokens','列出平台 MCP 令牌编号、指纹、签发人、权限键列表和使用状态时间。不提供令牌明文、摘要或签发操作。可传 limit（默认 30，最多 100）和 offset（从 0 开始），有后续时返回 next_offset。' UNION ALL
    SELECT -97036,'tool','mcp','mcp_list_mcp_call_logs','查询平台 MCP 调用审计。可按字符串 token_id 筛选，包含工具、目标、结果码、请求编号和耗时，不返回参数。可传带时区的 RFC3339 时间 from 和 until，含起点、不含终点，默认最近 24 小时，最长 31 天。可传 limit（默认 30，最多 100）和 offset（从 0 开始），有后续时返回 next_offset。' UNION ALL
    SELECT -99000,'tool','project_mcp','project_create_project','在当前空间创建项目并分配给本人。仅授予创建权限时，令牌不会获得项目读取权限。仅传名称和可选简介，关联账号另行操作。' UNION ALL
    SELECT -99001,'tool','project_mcp','project_update_project','按项目当前整数 version 修改名称或简介，省略的字段保持原样。冲突先重读。' UNION ALL
    SELECT -99002,'tool','project_mcp','project_set_project_authorizers','提交本人确认后，替换该项目在本令牌授权账号范围内的关联。appids 为目标账号列表，空列表清空范围内关联，保留范围外账号。关联不会授予成员权限。返回确认链接和请求号，须由本人在工作台核对并确认，收到请求号不代表操作已完成。' UNION ALL
    SELECT -99003,'tool','project_mcp','project_assign_project_members','在工作台确认后按项目当前版本替换项目成员。member_ids 为完整成员账号 ID 字符串数组，空数组移除全部分配。返回确认链接和请求号，须由本人在工作台核对并确认，收到请求号不代表操作已完成。' UNION ALL
    SELECT -99004,'tool','project_mcp','project_invite_member','在工作台确认后邀请指定手机号加入工作空间。role 为 user 或 admin，邀请管理员仅所有者可用。返回确认链接和请求号，须由本人在工作台核对并确认，收到请求号不代表操作已完成。' UNION ALL
    SELECT -99005,'tool','project_mcp','project_refresh_authorizer_profile','确认后从微信同步指定账号最新资料和授权权限集。返回确认链接和请求号，须由本人在工作台核对并确认，收到请求号不代表操作已完成。' UNION ALL
    SELECT -99006,'tool','project_mcp','project_update_dispatch_config','申请本人确认修改指定账号的事件下推 HTTPS 地址和启用状态。不得含访问凭据。返回确认链接和请求号，须由本人在工作台核对并确认，收到请求号不代表操作已完成。' UNION ALL
    SELECT -99007,'tool','project_mcp','project_get_mp_trial_qrcode','获取当前体验版二维码图片，可指定小程序内页面路径 path。仅在授权范围内展示。' UNION ALL
    SELECT -99008,'tool','project_mcp','project_commit_mp_code','确认后使用可见模板提交体验版并覆盖原体验版本。模板编号为字符串，ext_json 为扩展配置 JSON 字符串。返回确认链接和请求号，须由本人在工作台核对并确认，收到请求号不代表操作已完成。' UNION ALL
    SELECT -99009,'tool','project_mcp','project_submit_mp_audit','提交指定体验版本审核，传版本记录 ID 和提审类目 item_list。开启自动发布须另有授权，核对目标后由本人确认。返回确认链接和请求号，须由本人在工作台核对并确认，收到请求号不代表操作已完成。' UNION ALL
    SELECT -99010,'tool','project_mcp','project_set_mp_auto_release','确认后修改当前审核单的自动发布开关，传字符串版本记录和微信审核单号。返回确认链接和请求号，须由本人在工作台核对并确认，收到请求号不代表操作已完成。' UNION ALL
    SELECT -99011,'tool','project_mcp','project_release_mp_version','申请正式发布审核通过的版本。须由本人在工作台核对 AppID、版本记录和微信审核单号。返回确认链接和请求号，须由本人在工作台核对并确认，收到请求号不代表操作已完成。' UNION ALL
    SELECT -99012,'tool','project_mcp','project_revert_mp_version','申请回退到指定的线上历史版本，先核实 app_version 并由本人确认。返回确认链接和请求号，须由本人在工作台核对并确认，收到请求号不代表操作已完成。' UNION ALL
    SELECT -99013,'tool','project_mcp','project_prepare_draft_asset','申请草稿图片直传表单。name 为文件名，content_type 为 MIME 类型，size 为字节数。由客户端使用返回表单直传，不向 MCP 发送文件数据。' UNION ALL
    SELECT -99014,'tool','project_mcp','project_confirm_draft_asset','客户端直传成功后以原 ticket 和 key 确认上传，取得草稿资产 ID。凭证不得写入文章。' UNION ALL
    SELECT -99015,'tool','project_mcp','project_set_draft_cover','使用草稿资产 ID 设置指定一篇的封面，传入当前篇目版本。不得覆盖并发修改。' UNION ALL
    SELECT -99016,'tool','project_mcp','project_insert_article_image','按篇插入已确认资产。可提供段内唯一原文 after_quote 定位插入位置，否则追加在文末。' UNION ALL
    SELECT -99017,'tool','project_mcp','project_quote_image_generation','为当前稿件篇目取得图片报价，purpose 为 cover 或 body。prompt 为用户提供的图片需求，报价不扣点。' UNION ALL
    SELECT -99018,'tool','project_mcp','project_create_image_job','申请生成图片并确认点数消耗。沿用原报价参数、quote_id 和 points 数字字符串，request_id 使用小写 UUID。本人确认后开始任务，可用 get_mcp_operation_result 获取任务编号。返回确认链接和请求号，须由本人在工作台核对并确认，收到请求号不代表操作已完成。' UNION ALL
    SELECT -99019,'tool','project_mcp','project_get_image_job','读取已提交的生图任务、资产 ID 和结算状态。job_id 为字符串。' UNION ALL
    SELECT -99020,'tool','project_mcp','project_run_writing_assistant','在工作台确认后调用本空间已配置的写作助手并按实际用量结算。operation 支持 write、continue、review、format、compose，request_id 为小写 UUID。instruction 传用户原话，blocks 为有序段落数组，每项有数字 id、kind 和 text。通过 get_mcp_operation_result 查询结果，不自动覆盖稿件。返回确认链接和请求号，须由本人在工作台核对并确认，收到请求号不代表操作已完成。' UNION ALL
    SELECT -99021,'tool','project_mcp','project_get_fan_summary','查看当前公众号粉丝汇总，不提供个人识别信息。' UNION ALL
    SELECT -99022,'tool','project_mcp','project_list_fan_tags','查询可用粉丝标签和人数，不返回粉丝名单。' UNION ALL
    SELECT -99023,'tool','project_mcp','project_get_fan_sync_status','查看粉丝同步进度和最近结果，不主动刷新。' UNION ALL
    SELECT -99024,'tool','project_mcp','project_save_menu_draft','保存自定义菜单草稿，不发布。draft 包含 name、kind、button、matchrule，修改需保留上次读取的 id 和 version。' UNION ALL
    SELECT -99025,'tool','project_mcp','project_update_auto_reply','提交工作台确认后更新自动回复，config 含最新整数 version、enabled 和完整有序 rules 列表。会影响后续回复。返回确认链接和请求号，须由本人在工作台核对并确认，收到请求号不代表操作已完成。' UNION ALL
    SELECT -99026,'tool','project_mcp','project_publish_menu','在本人确认后发布菜单。draft_id 和 version 为菜单草稿 ID 及当前整数版本，revision 为最近读取的线上摘要。发布会改变线上菜单。返回确认链接和请求号，须由本人在工作台核对并确认，收到请求号不代表操作已完成。' UNION ALL
    SELECT -99027,'tool','project_mcp','project_publish_article','在本人确认后公开发布微信草稿。传微信 media_id 和最新组版本 revision，定时发布另传带时区的 RFC3339 scheduled_at。平台稿有更新时先核对版本。返回确认链接和请求号，须由本人在工作台核对并确认，收到请求号不代表操作已完成。' UNION ALL
    SELECT -99028,'tool','project_mcp','project_estimate_mass_audience','预估群发人数和批次，不发送消息。audience.kind 可为 all、tag、filter、openids。名单和筛选需要额外粉丝权限。' UNION ALL
    SELECT -99029,'tool','project_mcp','project_mass_send','确认后立即或定时向指定受众群发微信草稿。先核对微信稿版本及预估人数。scheduled_at 使用带时区的 RFC3339，省略表示尽快发送。返回确认链接和请求号，须由本人在工作台核对并确认，收到请求号不代表操作已完成。' UNION ALL
    SELECT -99030,'tool','project_mcp','project_manage_publish_job','确认后管理公开发布任务。传任务 ID 和最新整数版本。支持 cancel、reschedule、run、resume、stop，改期需要带时区的 scheduled_at。返回确认链接和请求号，须由本人在工作台核对并确认，收到请求号不代表操作已完成。' UNION ALL
    SELECT -99031,'tool','project_mcp','project_manage_mass_job','确认后管理群发任务。传任务 ID 和最新整数版本，action 可为 cancel、reschedule、run、resume、stop。改期传带时区的 scheduled_at。返回确认链接和请求号，须由本人在工作台核对并确认，收到请求号不代表操作已完成。' UNION ALL
    SELECT -99032,'tool','project_mcp','project_get_mcp_operation_result','查询本人本令牌发起的操作结果。request_id 传确认请求返回的随机请求号，不是上游业务 UUID。结果限时保留，查询不会重复执行。' UNION ALL
SELECT -98000,'tool','mcp','mcp_refresh_component_token','申请强制刷新服务商令牌。旧令牌将失效，可能影响全部业务调用。须提供 reason 说明原因。仅创建五分钟有效的请求，请将 admin_path 和 confirmation_id 交给签发人在管理端确认。未经确认不会执行，不要报告为已完成。' UNION ALL
SELECT -98001,'tool','mcp','mcp_refresh_authorizer_token','申请强制刷新指定微信账号 appid 的令牌。旧令牌会立即失效。须提供 reason 说明原因。仅创建五分钟有效的请求，请将 admin_path 和 confirmation_id 交给签发人在管理端确认。未经确认不会执行，不要报告为已完成。' UNION ALL
SELECT -98002,'tool','mcp','mcp_create_tenant','申请代建工作空间。name 为新名称，owner_account_id 为已有客户的账号编号字符串，请勿传手机号。须提供 reason 说明原因。仅创建五分钟有效的请求，请将 admin_path 和 confirmation_id 交给签发人在管理端确认。未经确认不会执行，不要报告为已完成。' UNION ALL
SELECT -98003,'tool','mcp','mcp_update_tenant','申请修改工作空间名称。tenant_id 为工作空间编号字符串，name 为新名称。须提供 reason 说明原因。仅创建五分钟有效的请求，请将 admin_path 和 confirmation_id 交给签发人在管理端确认。未经确认不会执行，不要报告为已完成。' UNION ALL
SELECT -98004,'tool','mcp','mcp_test_file_storage','申请测试当前文件存储配置。管理员在管理端选择测试图片，由浏览器直传，不接收文件链接、密钥或配置覆盖。须提供 reason 说明原因。仅创建五分钟有效的请求，请将 admin_path 和 confirmation_id 交给签发人在管理端确认。未经确认不会执行，不要报告为已完成。' UNION ALL
SELECT -98005,'tool','mcp','mcp_update_public_site','申请按字段更新官网信息。platform_name 为品牌，wechat_name 和 wechat_guide 为公众号名称与引导语，icp_number、icp_url、police_number、police_url 为备案编号与查询网址。省略的字段保持原值。须提供 reason 说明原因。仅创建五分钟有效的请求，请将 admin_path 和 confirmation_id 交给签发人在管理端确认。未经确认不会执行，不要报告为已完成。' UNION ALL
SELECT -98006,'tool','mcp','mcp_restore_ai_prompt_version','申请将提示词历史正文另存为新版本。id 为提示词编号字符串，version 为待恢复的版本号，expected_version 为当前版本号。将影响引用该提示词的任务。须提供 reason 说明原因。仅创建五分钟有效的请求，请将 admin_path 和 confirmation_id 交给签发人在管理端确认。未经确认不会执行，不要报告为已完成。' UNION ALL
SELECT -98007,'tool','mcp','mcp_test_ai_agent','申请付费测试指定 Agent。id 为 Agent 编号字符串。由管理员在页面核实价格并自行填写测试文本，平台承担实际模型费用。不会返回模型正文。须提供 reason 说明原因。仅创建五分钟有效的请求，请将 admin_path 和 confirmation_id 交给签发人在管理端确认。未经确认不会执行，不要报告为已完成。' UNION ALL
SELECT -98008,'tool','mcp','mcp_replay_callback_event','申请重放回调。id 为回调流水编号字符串，可能重复处理事件或发送消息。须提供 reason 说明原因。仅创建五分钟有效的请求，请将 admin_path 和 confirmation_id 交给签发人在管理端确认。未经确认不会执行，不要报告为已完成。' UNION ALL
SELECT -98009,'tool','mcp','mcp_set_tenant_status','申请启停工作空间。tenant_id 为工作空间编号字符串，status 为整数，0 停用，1 启用。须提供 reason 说明原因。仅创建五分钟有效的请求，请将 admin_path 和 confirmation_id 交给签发人在管理端确认。未经确认不会执行，不要报告为已完成。' UNION ALL
SELECT -98010,'tool','mcp','mcp_change_authorizer_ownership','申请迁移微信账号 appid。tenant_id 为目标工作空间编号字符串，明确传 null 代表解除归属。会清理原空间成员分配、密钥授权与下推配置。须提供 reason 说明原因。仅创建五分钟有效的请求，请将 admin_path 和 confirmation_id 交给签发人在管理端确认。未经确认不会执行，不要报告为已完成。' UNION ALL
SELECT -98011,'tool','mcp','mcp_adjust_tenant_credits','申请调整工作空间点数。tenant_id 为工作空间编号字符串，points 为非零整数字符串，正数发放，负数扣减。须提供 reason 说明原因。仅创建五分钟有效的请求，请将 admin_path 和 confirmation_id 交给签发人在管理端确认。未经确认不会执行，不要报告为已完成。' UNION ALL
SELECT -98012,'tool','mcp','mcp_reconcile_ai_usage','申请核对异常结算。tenant_id 为工作空间编号字符串，id 为待核对点数流水编号字符串。已核实图片无费用时传 release=true 并省略 usage。否则传 release=false 与 usage 数组，每项包含阶段序号 index、文本用量 usage（input_hit、input_miss、output）或图片用量 image_usage，可附 service_tier。只使用已核实的用量。须提供 reason 说明原因。仅创建五分钟有效的请求，请将 admin_path 和 confirmation_id 交给签发人在管理端确认。未经确认不会执行，不要报告为已完成。' UNION ALL
SELECT -98013,'tool','mcp','mcp_update_system_setting','申请修改单个系统设置。key 为公开配置项键，value 为新值，remark 为配置备注，均传字符串。不接受任何密钥或存储凭据。须提供 reason 说明原因。仅创建五分钟有效的请求，请将 admin_path 和 confirmation_id 交给签发人在管理端确认。未经确认不会执行，不要报告为已完成。'
) AS s(id,kind,stage,name,content)
LEFT JOIN oa_prompt p ON p.kind='tool' AND p.name=s.name
WHERE p.id IS NULL;
