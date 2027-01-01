package mpversion

import (
	"crypto/sha256"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/go-sql-driver/mysql"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
)

func TestScreenshotIDs(t *testing.T) {
	if got := ScreenshotIDs(" A||a|A| "); !slices.Equal(got, []string{"A", "a"}) {
		t.Fatalf("截图顺序或大小写变化: %q", got)
	}
	if got := ScreenshotIDs(" |\t| "); len(got) != 0 {
		t.Fatalf("空列表: %q", got)
	}
}

func TestScreenshotOwnership(t *testing.T) {
	bound := time.Unix(100, 0)
	later := time.Unix(110, 0)
	binding := ScreenshotBinding{TenantID: 7, BoundAt: bound}
	v := Version{ID: 8, AuthorizerAppID: "wxA", Stage: StageAuditFail, AuditID: 9, CreatedAt: later}
	if v.ScreenshotOwnedBy(binding) {
		t.Fatal("外部占位行的创建时间不能证明归属")
	}
	v.CommittedAt = &later
	if v.ScreenshotOwnedBy(binding) {
		t.Fatal("上传时间不能代替提审时间")
	}
	v.AuditEvidence = AuditEvidence{AuditEvidenceID: 9, AuditTenantID: 7, AuditBoundAt: &bound, AuditSubmittedAt: 105}
	for _, tc := range []struct {
		name  string
		alter func(*Version, *ScreenshotBinding)
		want  bool
	}{
		{"同一绑定", func(*Version, *ScreenshotBinding) {}, true},
		{"证据缺失", func(v *Version, _ *ScreenshotBinding) { v.AuditSubmittedAt = 0 }, false},
		{"绑定时间相等", func(v *Version, _ *ScreenshotBinding) { v.AuditSubmittedAt = 100 }, false},
		{"外部提审早于迁入", func(v *Version, _ *ScreenshotBinding) { v.AuditSubmittedAt = 90 }, false},
		{"提审后迁出", func(_ *Version, b *ScreenshotBinding) { b.TenantID = 8 }, false},
		{"同租户重新绑定", func(_ *Version, b *ScreenshotBinding) { b.BoundAt = bound.Add(time.Microsecond) }, false},
		{"缺少绑定", func(v *Version, _ *ScreenshotBinding) { v.AuditBoundAt = nil }, false},
		{"未绑定", func(v *Version, b *ScreenshotBinding) { v.AuditTenantID, b.TenantID = 0, 0 }, false},
		{"原行重新提审", func(v *Version, _ *ScreenshotBinding) { v.AuditID = 10 }, false},
		{"非驳回", func(v *Version, _ *ScreenshotBinding) { v.Stage = StageAuditOK }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row, current := v, binding
			tc.alter(&row, &current)
			if got := row.ScreenshotOwnedBy(current); got != tc.want {
				t.Fatalf("可见=%v, want %v", got, tc.want)
			}
		})
	}
}

func TestScreenshotJobMatches(t *testing.T) {
	key := ScreenshotKey{AppID: "wxA", VersionID: 8, AuditID: 9}
	job := ScreenshotJob{ScreenshotKey: key, MediaID: "a", Position: 2}
	if !job.matches(key, " A|A|a ") {
		t.Fatal("按首次出现位置匹配失败")
	}
	for _, altered := range []ScreenshotKey{{"wxa", 8, 9}, {"wxA", 7, 9}, {"wxA", 8, 10}} {
		if job.matches(altered, "A|a") {
			t.Fatalf("错误关联: %+v", altered)
		}
	}
	for _, raw := range []string{"a|A", "A", "A|B", ""} {
		if job.matches(key, raw) {
			t.Fatalf("素材或位置不符: %q", raw)
		}
	}
}

func screenshotRepo(t *testing.T) (*Repository, sqlmock.Sqlmock) {
	t.Helper()
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := m.ExpectationsWereMet(); err != nil {
			t.Error(err)
		}
		m.ExpectClose()
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return NewRepository(db, idgen.New(cache.NewLocal(), 1, 1)), m
}

func screenshotVersionRows(auditID int64, raw string) *sqlmock.Rows {
	bound := time.Unix(100, 0)
	return sqlmock.NewRows(strings.Fields("id app stage audit raw evidence tenant bound submitted current current_bound")).
		AddRow(8, "wxA", "audit_fail", auditID, raw, auditID, 7, bound, 105, 7, bound)
}

func TestScreenshotEnsureRace(t *testing.T) {
	r, m := screenshotRepo(t)
	key := ScreenshotKey{"wxA", 8, 9}
	m.ExpectQuery("SELECT v.id,.*FROM mp_version").WithArgs(8).WillReturnRows(screenshotVersionRows(9, " A|a|A "))
	lookup := func(id string, found bool) {
		digest := sha256.Sum256([]byte(id))
		rows := sqlmock.NewRows([]string{"media_id"})
		if found {
			rows.AddRow(id)
		}
		m.ExpectQuery("SELECT media_id FROM mp_audit_screenshot").WithArgs("wxA", 8, 9, digest[:]).WillReturnRows(rows)
	}
	lookup("A", true)
	lookup("a", false)
	digest := sha256.Sum256([]byte("a"))
	m.ExpectExec("INSERT INTO mp_audit_screenshot").WithArgs(int64(1), "wxA", 8, 9, digest[:], "a", 2, 7, time.Unix(100, 0), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg()).WillReturnError(&mysql.MySQLError{Number: 1062, Message: "uk_mp_audit_screenshot"})
	lookup("a", true)
	if err := r.Ensure(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	m.ExpectQuery("SELECT v.id,.*FROM mp_version").WithArgs(8).WillReturnRows(screenshotVersionRows(10, "a"))
	if err := r.Ensure(t.Context(), key); !errors.Is(err, ErrScreenshotStale) {
		t.Fatalf("换单后仍补建: %v", err)
	}
}

func TestScreenshotStatesRejectUnrelatedRows(t *testing.T) {
	r, m := screenshotRepo(t)
	for _, tc := range []struct {
		app, media, status string
		position, tenant   int
	}{
		{"wxB", "A", "ready", 1, 7}, {"wxA", "a", "ready", 1, 7}, {"wxA", "A", "ready", 2, 7},
		{"wxA", "A", "ready", 1, 8}, {"wxA", "A", "invalid", 1, 7},
	} {
		m.ExpectQuery("SELECT v.id,.*FROM mp_version").WithArgs(8).WillReturnRows(screenshotVersionRows(9, "A|a"))
		m.ExpectQuery("SELECT .* FROM mp_audit_screenshot WHERE").WithArgs("wxA", 8, 9).WillReturnRows(sqlmock.NewRows(strings.Fields("id app media position tenant bound status file last_retry")).
			AddRow(22, tc.app, tc.media, tc.position, tc.tenant, time.Unix(100, 0), tc.status, 42, nil))
		if items, err := r.ScreenshotStates(t.Context(), ScreenshotKey{"wxA", 8, 9}); !errors.Is(err, ErrScreenshotStale) || len(items) > 0 {
			t.Fatalf("unexpected scope or status: %+v err=%v", tc, err)
		}
	}
}

func TestScreenshotFillConditional(t *testing.T) {
	r, m := screenshotRepo(t)
	previous := &Version{ID: 8, AuthorizerAppID: "wxA", AuditID: 9, Stage: StageAuditFail, AuditEvidence: AuditEvidence{AuditScreenshotUnverified: true}}
	bound := time.Unix(100, 0)
	evidence := AuditEvidence{AuditEvidenceID: 9, AuditTenantID: 7, AuditBoundAt: &bound, AuditSubmittedAt: 105}
	for _, changed := range []int64{1, 0} {
		m.ExpectExec(`UPDATE mp_version SET audit_screenshot=\?.*WHERE id=\? AND CAST\(authorizer_appid AS BINARY\)=\? AND audit_id=\? AND stage='audit_fail' AND CAST\(audit_screenshot AS BINARY\)=\? AND audit_evidence_id=\? AND audit_tenant_id=\? AND audit_bound_at<=>\? AND audit_submitted_at=\? AND audit_screenshot_unverified=\?`).
			WithArgs(" A|B ", 9, 7, bound, 105, false, sqlmock.AnyArg(), 8, "wxA", 9, previous.AuditScreenshot, 0, 0, nil, 0, true).WillReturnResult(sqlmock.NewResult(0, changed))
		ok, err := r.FillAuditScreenshot(t.Context(), previous, " A|B ", evidence)
		previous.AuditScreenshot = " A|B "
		if err != nil || ok != (changed == 1) {
			t.Fatalf("补写=%v, err=%v", ok, err)
		}
	}
}

func TestScreenshotBeforeDownload(t *testing.T) {
	r, m := screenshotRepo(t)
	job := ScreenshotJob{ScreenshotKey: ScreenshotKey{"wxA", 8, 9}, ScreenshotBinding: ScreenshotBinding{7, time.Unix(100, 0)}, MediaID: "a", Position: 1, LeaseToken: "worker", LeaseUntil: time.Now().Add(90 * time.Second)}
	for _, tc := range []struct {
		audit int64
		raw   string
		valid bool
	}{
		{9, "a|b", true}, {9, "A|b", false}, {10, "a|b", false},
	} {
		m.ExpectQuery("SELECT v.id,.*FROM mp_version").WithArgs(8).WillReturnRows(screenshotVersionRows(tc.audit, tc.raw))
		if err := r.CheckScreenshot(t.Context(), job); (err == nil) != tc.valid || err != nil && !errors.Is(err, ErrScreenshotStale) {
			t.Fatalf("下载前校验: %v", err)
		}
	}
}

func TestScreenshotLeaseTakeover(t *testing.T) {
	r, m := screenshotRepo(t)
	bound := time.Unix(100, 0)
	now := time.Now()
	claim := func(at time.Time, attempts int) *ScreenshotJob {
		t.Helper()
		m.ExpectBegin()
		m.ExpectQuery("SELECT .* FROM mp_audit_screenshot WHERE .*lease_until<=.*FOR UPDATE SKIP LOCKED").WithArgs(at, at).
			WillReturnRows(sqlmock.NewRows(strings.Fields("id app version audit media position tenant bound attempts")).AddRow(12, "wxA", 8, 9, "a", 1, 7, bound, attempts))
		m.ExpectQuery("SELECT .* FROM mp_version .*FOR SHARE").WithArgs(8).WillReturnRows(screenshotVersionRows(9, "a"))
		until := at.Add(90 * time.Second)
		m.ExpectExec("UPDATE mp_audit_screenshot SET attempts=.*WHERE id=.*lease_until<=").WithArgs(sqlmock.AnyArg(), until, until, at, 12, at, at).WillReturnResult(sqlmock.NewResult(0, 1))
		m.ExpectCommit()
		job, err := r.Claim(t.Context(), at)
		if err != nil || job == nil || job.LeaseToken == "" || job.Attempts != attempts+1 || !job.LeaseUntil.Equal(until) {
			t.Fatalf("认领: %+v, %v", job, err)
		}
		return job
	}
	first := claim(now, 0)
	second := claim(first.LeaseUntil, 1)
	if first.LeaseToken == second.LeaseToken {
		t.Fatal("租约接管须生成新令牌")
	}
	for _, job := range []*ScreenshotJob{first, second} {
		m.ExpectBegin()
		m.ExpectQuery("SELECT .* FROM mp_version .*FOR SHARE").WithArgs(8).WillReturnRows(screenshotVersionRows(9, "a"))
		update := m.ExpectExec("UPDATE mp_audit_screenshot SET status=.*WHERE id=.*lease_token=.*lease_until>.*attempts=").
			WithArgs("ready", 42, sqlmock.AnyArg(), sqlmock.AnyArg(), 12, job.LeaseToken, sqlmock.AnyArg(), job.Attempts, "wxA", 8, 9, "a", 1, 7, bound)
		if job == first {
			update.WillReturnResult(sqlmock.NewResult(0, 0))
			m.ExpectRollback()
		} else {
			update.WillReturnResult(sqlmock.NewResult(0, 1))
			m.ExpectCommit()
		}
		err := r.Finish(t.Context(), *job, ScreenshotResult{FileID: 42})
		if job == first && !errors.Is(err, ErrScreenshotStale) || job == second && err != nil {
			t.Fatalf("写回: %v", err)
		}
	}
	m.ExpectBegin()
	m.ExpectQuery("SELECT .* FROM mp_version .*FOR SHARE").WithArgs(8).WillReturnRows(screenshotVersionRows(10, "a"))
	m.ExpectRollback()
	if err := r.Finish(t.Context(), *second, ScreenshotResult{FileID: 42}); !errors.Is(err, ErrScreenshotStale) {
		t.Fatalf("换单后仍写入: %v", err)
	}
}

func TestScreenshotTransition(t *testing.T) {
	now := time.Unix(200, 0)
	for _, tc := range []struct {
		attempt int
		result  ScreenshotResult
		want    string
	}{
		{1, ScreenshotResult{}, "failed"},
		{2, ScreenshotResult{RetryAt: now.Add(time.Minute)}, "pending"},
		{3, ScreenshotResult{RetryAt: now.Add(time.Minute)}, "failed"},
		{3, ScreenshotResult{FileID: 42}, "ready"},
	} {
		if got := tc.result.status(tc.attempt); got != tc.want {
			t.Errorf("第%d次 %+v: %s, want %s", tc.attempt, tc.result, got, tc.want)
		}
	}
}
