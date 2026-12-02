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
CREATE TABLE token_audit (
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
