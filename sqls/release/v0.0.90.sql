-- develop.sql — wx-component-pro 开发期累积 DDL 脚本
-- 数据库：MySQL 8.0 · 引擎：InnoDB · 字符集：utf8mb4_unicode_ci
-- 约定：所有表主键 BIGINT NOT NULL（有符号，禁止 UNSIGNED；无 AUTO_INCREMENT），由 Redis idgen 在 INSERT 前取号。
-- 约定：负数 id 区间预留给系统预置/特殊语义记录，idgen 只发正数。
-- 约定：禁止使用外键约束，参照完整性与级联删除一律由应用层保证（仅建索引）。
-- 说明：本文件只放**上次归档之后**新增的 DDL，对存量库整份跑即可。
--       攒够一轮后用 /sql-archive 冻结成 release/v<version>.sql，本文件重置为本占位。
-- 上次归档：v0.0.70（已固化为 release/v0.0.70.sql）。

-- MCP pricing tools. Preserve administrator edits on replay.
INSERT INTO oa_prompt (id,kind,stage,name,current_version_id,content)
SELECT s.id,s.kind,s.stage,s.name,0,s.content FROM (
    SELECT -140,'tool','mcp','mcp_list_model_billing','列出计费模型及提供商、上游型号、加价倍率和生图适配器。返回的 id 是定价和生图选择所用的模型编号，与上游 model 字段不同。' UNION ALL
    SELECT -141,'tool','mcp','mcp_upsert_model_billing','按 provider_name 与上游 model 新建或修改计费模型。先查询现有配置，确认提供商和型号。markup 为至少 1 的十进制字符串，更新时沿用原倍率，除非用户指定。省略 model_name 或 image_adapter 可保留原值。适配器可选 openai、seedream、toapis，空字符串停用生图能力。此操作不切换全局模型。' UNION ALL
    SELECT -142,'tool','mcp','mcp_list_model_prices','查询定价版本。可传入计费模型编号 model_id 筛选。is_current 表示当前时间已到达的最新版本，须同时检查 enabled。返回价格均为人民币，图片按张，Token 按百万。' UNION ALL
    SELECT -143,'tool','mcp','mcp_upsert_model_price','按官方定价配置一个完整版本。传入字符串 model_id、带时区的 RFC3339 生效时间 effective_at、enabled 和 meter。新价格省略 id，编辑同一模型的已有版本时传入该版本 id 并保留全部仍适用的字段。金额均为人民币十进制字符串，最多八位小数。text_token 按百万填写 input_miss_cost、input_hit_cost、output_cost。image_count 按张填写 output_image_cost，ToAPIs 生图仅用此模式。image_token 按百万填写 text_input_cost、image_output_cost 和 image_limits 的尺寸、质量及输入输出上限。分档可用 tiers，时间按北京时间，weekdays 周一为位 0，区间下限不含、上限包含，max 为 0 表示无上限。先核对型号、单位和生效时间，缺少币种换算依据或存在歧义时询问用户。保存后用 list_model_prices 回读。' UNION ALL
    SELECT -144,'tool','mcp','mcp_get_image_model','查询全局生图模型编号和计费模型的生图候选状态。model_id 为 null 表示停用。reason 区分适配器未启用、缺少密钥、无生效价格、当前版本已停用、非图片计费、仅支持按张及规格无法匹配。结合 list_model_prices 核对具体版本。' UNION ALL
    SELECT -145,'tool','mcp','mcp_set_image_model','设置公众号封面和正文共用的全局生图模型。先读取 get_image_model，使用可用候选的字符串 model_id。仅用户明确要求停用时传入 null。修改价格时无需调用本工具。'
) AS s(id,kind,stage,name,content)
LEFT JOIN oa_prompt p ON p.kind=s.kind AND p.name=s.name
WHERE p.id IS NULL;
