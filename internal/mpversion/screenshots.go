package mpversion

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
)

// ScreenshotIDs 按首次出现顺序分割微信素材，保留大小写。原始版本字段不改写。
func ScreenshotIDs(raw string) []string {
	var ids []string
	seen := make(map[string]bool)
	for id := range strings.SplitSeq(raw, "|") {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids
}

type ScreenshotKey struct {
	AppID              string
	VersionID, AuditID int64
}

type ScreenshotBinding struct {
	TenantID int64
	BoundAt  time.Time
}

func (b ScreenshotBinding) Equal(other ScreenshotBinding) bool {
	return b.TenantID > 0 && b.TenantID == other.TenantID && !b.BoundAt.IsZero() && b.BoundAt.Equal(other.BoundAt)
}

// ScreenshotOwnedBy 的入参必须是该 AppID 当前有效的绑定。秒级证据不能证明同一秒内的先后次序。
func (v *Version) ScreenshotOwnedBy(current ScreenshotBinding) bool {
	return !v.AuditScreenshotUnverified && v.Stage == StageAuditFail && v.AuditID > 0 && v.AuditEvidenceID == v.AuditID &&
		v.AuditBoundAt != nil && current.Equal(ScreenshotBinding{v.AuditTenantID, *v.AuditBoundAt}) &&
		v.AuditSubmittedAt > current.BoundAt.Unix() && v.AuditSubmittedAt <= time.Now().Unix()
}

const activeScreenshotBinding = `a.account_type=2 AND a.auth_status=1 AND a.tenant_id>0 AND a.tenant_bound_at IS NOT NULL
	AND (a.unauthorized_at IS NULL OR a.unauthorized_at<=a.tenant_bound_at)`

// ScreenshotBinding 只返回仍有有效归属的小程序；未绑定或撤权返回零值。
func (r *Repository) ScreenshotBinding(ctx context.Context, appID string) (ScreenshotBinding, error) {
	var b ScreenshotBinding
	err := r.db.QueryRowContext(ctx, `SELECT a.tenant_id,a.tenant_bound_at FROM authorizer a
		JOIN tenant t ON t.id=a.tenant_id AND t.status=1
		WHERE a.appid=? AND CAST(a.appid AS BINARY)=? AND `+activeScreenshotBinding, appID, appID).Scan(&b.TenantID, &b.BoundAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ScreenshotBinding{}, nil
	}
	if err != nil {
		return ScreenshotBinding{}, fmt.Errorf("mpversion.ScreenshotBinding: %w", err)
	}
	return b, nil
}

var ErrScreenshotStale = errors.New("mpversion: 截图归属、审核单、素材或租约已变化")

type ScreenshotStore interface {
	Ensure(ctx context.Context, key ScreenshotKey) error
	Claim(ctx context.Context, now time.Time) (*ScreenshotJob, error)
	Finish(ctx context.Context, job ScreenshotJob, result ScreenshotResult) error
}

var _ ScreenshotStore = (*Repository)(nil)

type ScreenshotJob struct {
	ScreenshotKey
	ScreenshotBinding
	ID                 int64
	MediaID            string
	Position, Attempts int
	LeaseToken         string
	LeaseUntil         time.Time
}

func (j ScreenshotJob) matches(key ScreenshotKey, raw string) bool {
	ids := ScreenshotIDs(raw)
	return j.ScreenshotKey == key && j.Position > 0 && j.Position <= len(ids) && ids[j.Position-1] == j.MediaID
}

// ScreenshotResult 有文件即成功，临时故障指定下次执行时间，零值表示永久失败。
type ScreenshotResult struct {
	FileID  int64
	RetryAt time.Time
}

const (
	screenshotLease       = 90 * time.Second
	maxScreenshotAttempts = 3
)

func (result ScreenshotResult) status(attempts int) string {
	if result.FileID > 0 {
		return "ready"
	}
	if !result.RetryAt.IsZero() && attempts < maxScreenshotAttempts {
		return "pending"
	}
	return "failed"
}

// screenshotVersion 用同一读视图核对账号绑定和审核单。认领和写回在事务内加共享锁，
// 只保护短暂的本地读写，不跨下载、上传持锁。
func (r *Repository) screenshotVersion(ctx context.Context, tx *sql.Tx, key ScreenshotKey) (*Version, ScreenshotBinding, error) {
	var v Version
	var b ScreenshotBinding
	const query = `SELECT v.id,v.authorizer_appid,v.stage,v.audit_id,v.audit_screenshot,
		v.audit_evidence_id,v.audit_tenant_id,v.audit_bound_at,v.audit_submitted_at,a.tenant_id,a.tenant_bound_at
		FROM mp_version v JOIN authorizer a ON a.appid=v.authorizer_appid AND CAST(a.appid AS BINARY)=CAST(v.authorizer_appid AS BINARY)
		JOIN tenant t ON t.id=a.tenant_id AND t.status=1 WHERE v.id=? AND v.audit_screenshot_unverified=0 AND ` + activeScreenshotBinding
	var row *sql.Row
	if tx == nil {
		row = r.db.QueryRowContext(ctx, query, key.VersionID)
	} else {
		row = tx.QueryRowContext(ctx, query+" FOR SHARE", key.VersionID)
	}
	err := row.Scan(&v.ID, &v.AuthorizerAppID, &v.Stage, &v.AuditID, &v.AuditScreenshot,
		&v.AuditEvidenceID, &v.AuditTenantID, &v.AuditBoundAt, &v.AuditSubmittedAt, &b.TenantID, &b.BoundAt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, b, fmt.Errorf("mpversion.screenshotVersion: %w", err)
	}
	if err != nil || v.AuthorizerAppID != key.AppID || v.AuditID != key.AuditID || !v.ScreenshotOwnedBy(b) {
		return nil, b, ErrScreenshotStale
	}
	return &v, b, nil
}

// FillAuditScreenshot 仅允许补空或核验同一素材。比对原快照，防止并发换单、补图或绑定证据被覆盖。
func (r *Repository) FillAuditScreenshot(ctx context.Context, previous *Version, raw string, evidence AuditEvidence) (bool, error) {
	if previous.AuditID <= 0 || previous.AuditScreenshot != "" && previous.AuditScreenshot != raw {
		return false, nil
	}
	res, err := r.db.ExecContext(ctx, `UPDATE mp_version SET audit_screenshot=?,audit_evidence_id=?,audit_tenant_id=?,
		audit_bound_at=?,audit_submitted_at=?,audit_screenshot_unverified=?,updated_at=?
		WHERE id=? AND CAST(authorizer_appid AS BINARY)=? AND audit_id=? AND stage='audit_fail'
		AND CAST(audit_screenshot AS BINARY)=? AND audit_evidence_id=? AND audit_tenant_id=?
		AND audit_bound_at<=>? AND audit_submitted_at=? AND audit_screenshot_unverified=?`,
		raw, evidence.AuditEvidenceID, evidence.AuditTenantID, evidence.AuditBoundAt, evidence.AuditSubmittedAt, evidence.AuditScreenshotUnverified, time.Now(),
		previous.ID, previous.AuthorizerAppID, previous.AuditID, previous.AuditScreenshot, previous.AuditEvidenceID, previous.AuditTenantID,
		previous.AuditBoundAt, previous.AuditSubmittedAt, previous.AuditScreenshotUnverified)
	if err != nil {
		return false, fmt.Errorf("mpversion.FillAuditScreenshot: %w", err)
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// Ensure 只插入缺少的素材；并发补建、重推不会改变已有结果、重试次数或租约。
func (r *Repository) Ensure(ctx context.Context, key ScreenshotKey) error {
	v, b, err := r.screenshotVersion(ctx, nil, key)
	if err != nil {
		return err
	}
	for i, id := range ScreenshotIDs(v.AuditScreenshot) {
		job := ScreenshotJob{ScreenshotKey: key, ScreenshotBinding: b, MediaID: id, Position: i + 1}
		if err := r.ensureScreenshot(ctx, job); err != nil {
			return fmt.Errorf("mpversion.Ensure: %w", err)
		}
	}
	return nil
}

func (r *Repository) ensureScreenshot(ctx context.Context, j ScreenshotJob) error {
	digest := sha256.Sum256([]byte(j.MediaID))
	lookup := func() error {
		var mediaID string
		err := r.db.QueryRowContext(ctx, `SELECT media_id FROM mp_audit_screenshot
			WHERE authorizer_appid=? AND version_id=? AND audit_id=? AND media_digest=?`, j.AppID, j.VersionID, j.AuditID, digest[:]).Scan(&mediaID)
		if err == nil && mediaID != j.MediaID {
			return ErrScreenshotStale
		}
		return err
	}
	if err := lookup(); !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	now := time.Now()
	err := r.ids.Insert(ctx, "mp_audit_screenshot", func(id int64) error {
		_, err := r.db.ExecContext(ctx, `INSERT INTO mp_audit_screenshot
			(id,authorizer_appid,version_id,audit_id,media_digest,media_id,position,tenant_id,tenant_bound_at,next_at,created_at,updated_at)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`, id, j.AppID, j.VersionID, j.AuditID, digest[:], j.MediaID, j.Position, j.TenantID, j.BoundAt, now, now, now)
		return err
	})
	if database.IsDuplicateKey(err, "uk_mp_audit_screenshot") {
		return lookup()
	}
	return err
}

type ScreenshotState struct {
	ScreenshotJob
	Status      string
	FileID      int64
	LastRetryAt *time.Time
}

var ErrScreenshotCooldown = errors.New("mpversion: 请稍后再重试截图")

const screenshotRetryInterval = time.Minute

func (s ScreenshotState) RetryLimited(now time.Time) bool {
	return s.LastRetryAt != nil && now.Before(s.LastRetryAt.Add(screenshotRetryInterval))
}

// ScreenshotStates 以当前驳回记录为准；任务尚未补建也保留对应位置，不在读取时写库。
func (r *Repository) ScreenshotStates(ctx context.Context, key ScreenshotKey) ([]ScreenshotState, error) {
	v, b, err := r.screenshotVersion(ctx, nil, key)
	if err != nil {
		return nil, err
	}
	ids := ScreenshotIDs(v.AuditScreenshot)
	states := make([]ScreenshotState, len(ids))
	for i, id := range ids {
		states[i] = ScreenshotState{ScreenshotJob: ScreenshotJob{ScreenshotKey: key, ScreenshotBinding: b, MediaID: id, Position: i + 1}, Status: "pending"}
	}
	if len(states) == 0 {
		return states, nil
	}
	rows, err := r.db.QueryContext(ctx, `SELECT id,authorizer_appid,media_id,position,tenant_id,tenant_bound_at,status,file_id,last_retry_at
		FROM mp_audit_screenshot WHERE authorizer_appid=? AND version_id=? AND audit_id=?`, key.AppID, key.VersionID, key.AuditID)
	if err != nil {
		return nil, fmt.Errorf("mpversion.ScreenshotStates: %w", err)
	}
	defer rows.Close() //nolint:errcheck // 只读游标。
	for rows.Next() {
		var row ScreenshotState
		row.ScreenshotKey = key
		if err := rows.Scan(&row.ID, &row.AppID, &row.MediaID, &row.Position, &row.TenantID, &row.BoundAt, &row.Status, &row.FileID, &row.LastRetryAt); err != nil {
			return nil, fmt.Errorf("mpversion.ScreenshotStates scan: %w", err)
		}
		if row.AppID != key.AppID || !b.Equal(row.ScreenshotBinding) || row.Position <= 0 || row.Position > len(ids) || ids[row.Position-1] != row.MediaID {
			return nil, ErrScreenshotStale
		}
		switch row.Status {
		case "pending", "ready", "failed":
			states[row.Position-1] = row
		default:
			return nil, ErrScreenshotStale
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("mpversion.ScreenshotStates rows: %w", err)
	}
	return states, nil
}

// RetryScreenshot 只重置当前审核单的失败项。时间条件与状态转换一起落库，防止多实例重复重试。
func (r *Repository) RetryScreenshot(ctx context.Context, j ScreenshotJob) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // 提交后事务已结束。
	if err := r.checkScreenshot(ctx, tx, j); err != nil {
		return err
	}
	now := time.Now()
	res, err := tx.ExecContext(ctx, `UPDATE mp_audit_screenshot SET status='pending',attempts=0,next_at=?,last_retry_at=?,updated_at=?
		WHERE id=? AND status='failed' AND authorizer_appid=? AND version_id=? AND audit_id=? AND media_id=? AND position=?
		AND tenant_id=? AND tenant_bound_at=? AND (last_retry_at IS NULL OR last_retry_at<=?)`,
		now, now, now, j.ID, j.AppID, j.VersionID, j.AuditID, j.MediaID, j.Position, j.TenantID, j.BoundAt, now.Add(-screenshotRetryInterval))
	if err != nil {
		return fmt.Errorf("mpversion.RetryScreenshot: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrScreenshotCooldown
	}
	return tx.Commit()
}

// CheckScreenshot 在外部 I/O 前复核当前归属、审核单和素材；最终落库时还会在事务中锁定重查。
func (r *Repository) CheckScreenshot(ctx context.Context, job ScreenshotJob) error {
	return r.checkScreenshot(ctx, nil, job)
}

func (r *Repository) checkScreenshot(ctx context.Context, tx *sql.Tx, job ScreenshotJob) error {
	v, b, err := r.screenshotVersion(ctx, tx, job.ScreenshotKey)
	if err != nil {
		return err
	}
	if !b.Equal(job.ScreenshotBinding) || !job.matches(ScreenshotKey{v.AuthorizerAppID, v.ID, v.AuditID}, v.AuditScreenshot) {
		return ErrScreenshotStale
	}
	return nil
}

// Claim 跳过其他实例正在认领的行。租约过期后沿用同一到期索引接管，生成新令牌隔离旧领取者。
func (r *Repository) Claim(ctx context.Context, now time.Time) (*ScreenshotJob, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck // 提交后事务已结束。
	var j ScreenshotJob
	const due = `status='pending' AND next_at<=? AND (lease_until IS NULL OR lease_until<=?)`
	err = tx.QueryRowContext(ctx, `SELECT id,authorizer_appid,version_id,audit_id,media_id,position,tenant_id,tenant_bound_at,attempts
		FROM mp_audit_screenshot WHERE `+due+` ORDER BY next_at LIMIT 1 FOR UPDATE SKIP LOCKED`, now, now).
		Scan(&j.ID, &j.AppID, &j.VersionID, &j.AuditID, &j.MediaID, &j.Position, &j.TenantID, &j.BoundAt, &j.Attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("mpversion.Claim: %w", err)
	}
	err = r.checkScreenshot(ctx, tx, j)
	if err != nil && !errors.Is(err, ErrScreenshotStale) {
		return nil, err
	}
	if err != nil || j.Attempts >= maxScreenshotAttempts {
		// 旧单或第三次领取后进程退出，停止调度，避免队头永久阻塞。
		_, err = tx.ExecContext(ctx, `UPDATE mp_audit_screenshot SET status='failed',lease_token='',lease_until=NULL,updated_at=? WHERE id=?`, now, j.ID)
		if err != nil {
			return nil, err
		}
		return nil, tx.Commit()
	}
	j.LeaseToken, j.LeaseUntil = rand.Text(), now.Add(screenshotLease)
	res, err := tx.ExecContext(ctx, `UPDATE mp_audit_screenshot SET attempts=attempts+1,lease_token=?,lease_until=?,next_at=?,updated_at=?
		WHERE id=? AND `+due, j.LeaseToken, j.LeaseUntil, j.LeaseUntil, now, j.ID, now, now)
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	j.Attempts++
	return &j, nil
}

// Finish 只有未过期的当前领取者能完成。失效任务不写入文件关联。
func (r *Repository) Finish(ctx context.Context, j ScreenshotJob, result ScreenshotResult) error {
	if j.LeaseToken == "" || !j.LeaseUntil.After(time.Now()) {
		return ErrScreenshotStale
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // 提交后事务已结束。
	if err := r.checkScreenshot(ctx, tx, j); err != nil {
		return err
	}
	now := time.Now()
	status := result.status(j.Attempts)
	next := now
	if status == "pending" {
		next = result.RetryAt
	}
	res, err := tx.ExecContext(ctx, `UPDATE mp_audit_screenshot SET status=?,file_id=?,next_at=?,lease_token='',lease_until=NULL,updated_at=?
		WHERE id=? AND status='pending' AND lease_token=? AND lease_until>? AND attempts=?
		AND authorizer_appid=? AND version_id=? AND audit_id=? AND media_id=? AND position=? AND tenant_id=? AND tenant_bound_at=?`,
		status, result.FileID, next, now, j.ID, j.LeaseToken, now, j.Attempts, j.AppID, j.VersionID, j.AuditID, j.MediaID, j.Position, j.TenantID, j.BoundAt)
	if err != nil {
		return fmt.Errorf("mpversion.Finish: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrScreenshotStale
	}
	return tx.Commit()
}
