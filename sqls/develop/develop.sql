-- develop.sql — wx-component-pro 开发期累积 DDL 脚本
-- 数据库：MySQL 8.0 · 引擎：InnoDB · 字符集：utf8mb4_unicode_ci
-- 约定：所有表主键 BIGINT NOT NULL（有符号，禁止 UNSIGNED；无 AUTO_INCREMENT），由 Redis idgen 在 INSERT 前取号。
-- 约定：负数 id 区间预留给系统预置/特殊语义记录，idgen 只发正数。
-- 约定：禁止使用外键约束，参照完整性与级联删除一律由应用层保证（仅建索引）。
-- 说明：本文件只放**上次归档之后**新增的 DDL，对存量库整份跑即可。
--       攒够一轮后用 /sql-archive 冻结成 release/v<version>.sql，本文件重置为本占位。
-- 上次归档：v0.0.320（已固化为 release/v0.0.320.sql）。

-- 审核截图归属。audit_evidence_id 防止旧实例提审时复用同一版本行、遗留前一单的证据。
ALTER TABLE mp_version ADD COLUMN audit_evidence_id BIGINT NOT NULL DEFAULT 0 COMMENT '归属证据对应的微信审核单号';
ALTER TABLE mp_version ADD COLUMN audit_tenant_id BIGINT NOT NULL DEFAULT 0 COMMENT '提审时的工作空间，0 表示无可信归属';
ALTER TABLE mp_version ADD COLUMN audit_bound_at DATETIME(6) NULL DEFAULT NULL COMMENT '提审时账号绑定版本';
ALTER TABLE mp_version ADD COLUMN audit_submitted_at BIGINT NOT NULL DEFAULT 0 COMMENT '可信提审时间，Unix 秒，0 表示未知';
ALTER TABLE mp_version ADD COLUMN audit_screenshot_unverified TINYINT NOT NULL DEFAULT 1 COMMENT '截图来源尚未核验，保留原始字段但不开放存档';

-- 旧单只认自生成的提审事件；不以版本创建、代码上传或回调入库时间推断提审时间。
-- 按原始秒值取证，读取时再与绑定时刻严格比较，避免依赖部署会话的时区。
UPDATE mp_version v
JOIN (
  SELECT CAST(authorizer_appid AS BINARY) AS appid, payload->>'$.AuditID' AS audit_no,
         MIN(tenant_id) AS tenant_id, MIN(received_at) AS received_at,
         MIN(CAST(payload->>'$.CreateTime' AS SIGNED)) AS submitted_at
  FROM callback_event
  WHERE source=2 AND msg_type='event' AND info_type='' AND tenant_id>0
    AND idempotency_key LIKE 'wevt:wxc_audit_submit:%'
    AND payload->>'$.Event'='wxc_audit_submit'
    AND CAST(payload->>'$.AuthorizerAppid' AS BINARY)=CAST(authorizer_appid AS BINARY)
    AND JSON_TYPE(payload->'$.AuditID')='INTEGER' AND JSON_TYPE(payload->'$.CreateTime')='INTEGER'
  GROUP BY CAST(authorizer_appid AS BINARY), payload->>'$.AuditID'
  HAVING COUNT(*)=1
) e ON e.appid=CAST(v.authorizer_appid AS BINARY) AND e.audit_no=CAST(v.audit_id AS CHAR)
JOIN authorizer a ON a.appid=v.authorizer_appid AND CAST(a.appid AS BINARY)=e.appid AND a.tenant_id=e.tenant_id
-- 旧处理器可能用收件时间填 audited_at。只认同账号、同绑定且素材完全一致的驳回原文。
LEFT JOIN callback_event f ON f.authorizer_appid=v.authorizer_appid AND CAST(f.authorizer_appid AS BINARY)=e.appid
  AND f.tenant_id=e.tenant_id AND f.received_at>e.received_at AND f.source=2 AND f.msg_type='event' AND f.info_type=''
  AND f.payload->>'$.Event'='weapp_audit_fail' AND CAST(f.payload->>'$.AuthorizerAppid' AS BINARY)=e.appid
  AND v.stage='audit_fail' AND OCTET_LENGTH(v.audit_screenshot)>0
  AND CAST(f.payload->>'$.ScreenShot' AS BINARY)=CAST(v.audit_screenshot AS BINARY)
  AND JSON_TYPE(f.payload->'$.ScreenShot')='STRING'
  AND CASE
        WHEN (f.payload->'$.FailTime' IS NULL OR f.payload->>'$.FailTime'='0') AND JSON_TYPE(f.payload->'$.CreateTime')='INTEGER'
          THEN CAST(f.payload->>'$.CreateTime' AS SIGNED)
        WHEN JSON_TYPE(f.payload->'$.FailTime')='INTEGER' THEN CAST(f.payload->>'$.FailTime' AS SIGNED)
      END BETWEEN e.submitted_at+1 AND UNIX_TIMESTAMP()
SET v.audit_evidence_id=v.audit_id, v.audit_tenant_id=e.tenant_id,
    v.audit_bound_at=a.tenant_bound_at, v.audit_submitted_at=e.submitted_at,
    v.audit_screenshot_unverified=IF(f.id IS NULL,1,0)
WHERE v.audit_evidence_id=0 AND v.audit_id>0 AND v.stage IN ('auditing','audit_fail')
  AND a.auth_status=1 AND a.account_type=2 AND a.tenant_bound_at IS NOT NULL
  AND (a.unauthorized_at IS NULL OR a.unauthorized_at<=a.tenant_bound_at)
  AND e.received_at>a.tenant_bound_at AND e.submitted_at>0 AND e.submitted_at<=UNIX_TIMESTAMP();

CREATE TABLE IF NOT EXISTS mp_audit_screenshot (
  id               BIGINT NOT NULL,
  authorizer_appid VARCHAR(32) COLLATE utf8mb4_bin NOT NULL,
  version_id       BIGINT NOT NULL,
  audit_id         BIGINT NOT NULL,
  media_digest     BINARY(32) NOT NULL COMMENT '原始 media_id 字节的 SHA-256',
  media_id         VARCHAR(1024) COLLATE utf8mb4_bin NOT NULL,
  position         INT NOT NULL COMMENT '首次出现顺序，从 1 开始',
  tenant_id        BIGINT NOT NULL,
  tenant_bound_at  DATETIME(6) NOT NULL,
  status           VARCHAR(16) NOT NULL DEFAULT 'pending' COMMENT 'pending / ready / failed',
  attempts         INT NOT NULL DEFAULT 0,
  next_at          DATETIME(6) NOT NULL COMMENT '下次执行或租约到期时刻',
  last_retry_at    DATETIME(6) NULL DEFAULT NULL COMMENT '最近一次手动重试时间，自动调度不刷新',
  lease_token      VARBINARY(64) NOT NULL DEFAULT '',
  lease_until      DATETIME(6) NULL DEFAULT NULL,
  file_id          BIGINT NOT NULL DEFAULT 0,
  created_at       DATETIME(6) NOT NULL,
  updated_at       DATETIME(6) NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_mp_audit_screenshot (authorizer_appid, version_id, audit_id, media_digest),
  KEY idx_mp_audit_screenshot_due (status, next_at, lease_until)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='小程序代码审核驳回截图与私有存档任务';
