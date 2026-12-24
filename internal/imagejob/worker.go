package imagejob

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/aicredit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

const selectJob = `SELECT id,tenant_id,actor_id,appid,request_key,fingerprint,credit_id,state,snapshot,task_id,storage_result,revision FROM image_job`

func scanJob(row *sql.Row) (job, error) {
	var j job
	var snapshot, result []byte
	err := row.Scan(&j.ID, &j.WorkspaceID, &j.ActorID, &j.AppID, &j.RequestID, &j.Fingerprint, &j.CreditID, &j.State, &snapshot, &j.TaskID, &result, &j.Revision)
	if err != nil {
		return j, err
	}
	if err = json.Unmarshal(snapshot, &j.Snapshot); err == nil && len(result) > 0 {
		err = json.Unmarshal(result, &j.Result)
	}
	return j, err
}

type Stats struct {
	Processed int `json:"processed"`
	Skipped   int `json:"skipped"`
}

const normalDue = `state='submitted' AND lease_until IS NULL AND next_at<=NOW(3)`
const recoveryDue = `(state IN ('queued','submitting','submitted','settling') AND lease_until<=NOW(3))
 OR (state IN ('queued','settling') AND lease_until IS NULL AND next_at<=NOW(3))
 OR (state='submitted' AND lease_until IS NULL AND next_at<=DATE_SUB(NOW(3), INTERVAL 1 MINUTE))`

// Poll only advances accepted tasks. Expired workers are reclaimed exclusively by ops.
func (s *Service) Poll(ctx context.Context) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if _, err := s.schedule(ctx, normalDue, 20); err != nil && ctx.Err() == nil {
				slog.ErrorContext(ctx, "生图轮询失败", "err", err)
			}
		}
	}
}

func (s *Service) Reconcile(ctx context.Context, limit int) (Stats, error) {
	return s.schedule(ctx, recoveryDue, limit)
}

func (s *Service) schedule(ctx context.Context, where string, limit int) (Stats, error) {
	var stats Stats
	rows, err := s.DB.QueryContext(ctx, "SELECT id,state,revision FROM image_job WHERE "+where+" ORDER BY next_at,id LIMIT ?", limit)
	if err != nil {
		return stats, err
	}
	defer rows.Close() //nolint:errcheck // read only
	type item struct {
		id      int64
		state   string
		version int64
	}
	var batch []item
	for rows.Next() {
		var x item
		if err = rows.Scan(&x.id, &x.state, &x.version); err != nil {
			return stats, err
		}
		batch = append(batch, x)
	}
	if err = rows.Err(); err != nil {
		return stats, err
	}
	for _, x := range batch {
		ok, err := s.claim(ctx, x.id, x.state, x.version)
		if err != nil {
			return stats, err
		}
		if !ok {
			stats.Skipped++
			continue
		}
		stats.Processed++
		go s.run(x.id, x.version+1, x.state)
	}
	return stats, nil
}

// Persist submission intent before any potentially billable HTTP call.
// A worker that dies past this boundary may never submit the same job again.
func (s *Service) claim(ctx context.Context, id int64, state string, rev int64) (bool, error) {
	lease := 60
	next := state
	if state == "queued" {
		next = "submitting"
		lease = int(oaedit.TotalTimeout.Seconds()) + 30
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE image_job SET state=?,revision=revision+1,lease_until=DATE_ADD(NOW(3),INTERVAL ? SECOND)
 WHERE id=? AND state=? AND revision=? AND (lease_until IS NULL OR lease_until<=NOW(3))`, next, lease, id, state, rev)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (s *Service) submit(id int64) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ok, err := s.claim(ctx, id, "queued", 0)
	if err != nil {
		slog.ErrorContext(ctx, "领取生图任务失败", "job_id", id, "err", err)
	}
	if ok {
		s.run(id, 1, "queued")
	}
}

func (j job) action(now time.Time) string {
	switch j.State {
	case "queued":
		if !now.Before(j.Snapshot.Deadline) {
			return "release"
		}
		return "submit"
	case "submitting":
		return "review"
	case "submitted":
		if !now.Before(j.Snapshot.Deadline) {
			return "review"
		}
		return "query"
	case "settling":
		return "settle"
	}
	return ""
}

func (s *Service) run(id, rev int64, previous string) {
	timeout := 45 * time.Second
	if previous == "queued" {
		timeout = oaedit.TotalTimeout + 15*time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	j, err := scanJob(s.DB.QueryRowContext(ctx, selectJob+" WHERE id=? AND revision=?", id, rev))
	if errors.Is(err, sql.ErrNoRows) {
		return
	}
	if err == nil {
		j.State = previous
		err = s.advance(ctx, j)
	}
	if err != nil {
		slog.ErrorContext(ctx, "生图任务待补偿", "job_id", id, "err", err)
	}
}

func (s *Service) advance(ctx context.Context, j job) error {
	action := j.action(time.Now())
	switch action {
	case "settle":
		return s.settle(ctx, j)
	case "release":
		return s.fail(j, "任务已过期，尚未提交", aicredit.ImageRelease)
	case "review":
		return s.fail(j, "上游结果不明，请核对", aicredit.ImageReview)
	case "submit", "query":
	default:
		return nil
	}
	sn := j.Snapshot
	binding, err := s.Binding(ctx, j.WorkspaceID, j.AppID)
	if err != nil && action == "query" {
		return s.deferQuery(j)
	}
	if err != nil || binding != sn.Binding {
		return s.unavailable(j, "公众号授权已变化")
	}
	m, err := s.Models.ReconnectImage(ctx, sn.Model, sn.Digest)
	if err != nil && action == "query" && !errors.Is(err, oaedit.ErrImageConnectionChanged) {
		return s.deferQuery(j)
	}
	if err != nil {
		return s.unavailable(j, "生图连接不可用")
	}
	store, err := s.Storage(ctx)
	if err != nil && action == "query" {
		return s.deferQuery(j)
	}
	if err != nil || store.Origin() != sn.Origin {
		return s.unavailable(j, "文件服务不可用")
	}
	call, cancel := context.WithDeadline(ctx, sn.Deadline)
	defer cancel()
	operation := sn.Operation
	if action == "query" {
		operation = "query_image"
	}
	call = oaedit.WithModelAccess(call, oaedit.ModelAccess{WorkspaceID: j.WorkspaceID, UserID: j.ActorID, AppID: j.AppID, RunKey: aicredit.ImageRunKey(j.ID), Round: 1, Operation: operation, ProviderName: m.ProviderName, Model: m.Model}, s.Models.SaveModelAccess)
	var result oaedit.ImageResult
	if action == "submit" {
		if call.Err() != nil {
			return s.fail(j, "任务已过期，尚未提交", aicredit.ImageRelease)
		}
		result, err = oaedit.Generate(call, m, sn.Prompt)
	} else {
		result, err = oaedit.Query(call, m, j.TaskID)
	}
	if errors.Is(err, oaedit.ErrImagePending) || err == nil && len(result.Bytes) == 0 && result.TaskID != "" {
		if result.TaskID != "" {
			j.TaskID = result.TaskID
		}
		return s.deferQuery(j)
	}
	j.Result.UsageReported = result.UsageReported && !result.Review
	j.Result.Credits, j.Result.CostUSD = result.Credits, result.CostUSD
	if result.TaskID != "" {
		j.TaskID = result.TaskID
	}
	if err != nil {
		j.Result.Finish.RequestID = result.RequestID
		if errors.Is(err, oaedit.ErrImageRejected) {
			return s.fail(j, "上游拒绝生成或已退款", aicredit.ImageRelease)
		}
		return s.fail(j, "生成结果无法确认，请核对", aicredit.ImageReview)
	}
	file, spec, saveErr := saveImage(ctx, store, j.WorkspaceID, result.Bytes)
	spec.Quality = m.Spec.Quality
	j.Result.File = file
	if saveErr != nil {
		j.Result.Failure = "图片已生成，保存失败"
	}
	j.Result.Finish = delivery(m.Meter, spec, result, file != nil)
	return s.record(j)
}

func (s *Service) deferQuery(j job) error {
	write, stop := context.WithTimeout(context.Background(), 8*time.Second)
	defer stop()
	_, err := s.DB.ExecContext(write, `UPDATE image_job SET state='submitted',task_id=?,lease_until=NULL,revision=revision+1,next_at=DATE_ADD(NOW(3),INTERVAL 5 SECOND) WHERE id=? AND revision=?`, j.TaskID, j.ID, j.Revision)
	return err
}

func (s *Service) unavailable(j job, message string) error {
	if j.State == "queued" {
		return s.fail(j, message, aicredit.ImageRelease)
	}
	return s.fail(j, message+"，请核对", aicredit.ImageReview)
}

func delivery(meter oaedit.PriceMeter, spec oaedit.ImageSpec, r oaedit.ImageResult, delivered bool) aicredit.ImageFinish {
	f := aicredit.ImageFinish{Usage: r.Usage, RequestID: r.RequestID, ServiceTier: r.ServiceTier, Disposition: aicredit.ImageReview}
	if r.Refunded {
		f.Disposition = aicredit.ImageRelease
		return f
	}
	if !delivered || r.Review {
		return f
	}
	if meter == oaedit.ImageCount {
		f.Usage = &oaedit.ImageUsage{OutputImages: 1, OutputSizes: []oaedit.ImageSpec{spec}}
	}
	if f.Usage != nil {
		f.Disposition = aicredit.ImageCharge
	}
	return f
}

func (s *Service) fail(j job, message string, d aicredit.ImageDisposition) error {
	j.Result.Failure = message
	j.Result.Finish.Disposition = d
	return s.record(j)
}

func (s *Service) record(j job) error {
	f := &j.Result.Finish
	f.WorkspaceID, f.EntryID, f.FinishedAt = j.WorkspaceID, j.CreditID, time.Now().UTC()
	if f.RequestID == "" {
		f.RequestID = j.TaskID
	}
	data, err := json.Marshal(j.Result)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := s.DB.ExecContext(ctx, `UPDATE image_job SET state='settling',storage_result=?,task_id=?,revision=revision+1,next_at=NOW(3),lease_until=DATE_ADD(NOW(3),INTERVAL 30 SECOND) WHERE id=? AND revision=?`, data, j.TaskID, j.ID, j.Revision)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if n == 0 || err != nil {
		return err
	}
	j.Revision++
	return s.settle(ctx, j)
}

func (s *Service) settle(ctx context.Context, j job) error {
	if err := s.Credits.CompleteImageUsage(ctx, j.Snapshot.Usage, j.Snapshot.Model, j.Result.Finish, j.Result.UsageReported); err != nil {
		return err
	}
	if err := s.Credits.FinishImage(ctx, j.Result.Finish); err != nil {
		return err
	}
	state := "failed"
	if j.Result.File != nil {
		state = "succeeded"
	}
	_, err := s.DB.ExecContext(ctx, `UPDATE image_job SET state=?,revision=revision+1,lease_until=NULL,next_at=NULL WHERE id=? AND revision=? AND state='settling'`, state, j.ID, j.Revision)
	return err
}
