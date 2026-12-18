//go:build integration

package officialcontent

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/aicredit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/secretbox"
)

func TestAsyncImagePersistsBeforeSubmission(t *testing.T) {
	jobs, scope, in, _, _ := setupImageJob(t, true, nil, nil)
	db := jobs.Content.Jobs.db
	ids := testdb.IDGen(t, db, "official_image_job", "official_image_job_request", "official_image_job_attempt", "official_image_job_toapis",
		"official_draft_asset", "oa_credit_wallet", "oa_credit_entry", "oa_model", "oa_model_price", "authorizer")
	jobs.Content.Jobs = NewRepository(db, ids)
	credits := aicredit.NewRepository(db, ids)
	box, err := secretbox.New(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	const base = "http://127.0.0.1:42672/v1"
	models := oaedit.NewModelRepository(db, ids, box, base, nil, "")
	model, err := models.Create(t.Context(), oaedit.ModelSettingsInput{Name: "ToAPIs fixture", Model: "gpt-image-2", Endpoint: base, Markup: "1", APIKey: "test-only"})
	if err != nil {
		t.Fatal(err)
	}
	var enabled bool
	var pointValue string
	if err := db.QueryRow(`SELECT enabled,point_value FROM oa_credit_config WHERE id=-1`).Scan(&enabled, &pointValue); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testdb.Exec(t, db, `UPDATE oa_credit_config SET enabled=?,point_value=? WHERE id=-1`, enabled, pointValue)
		testdb.Exec(t, db, `DELETE FROM official_image_job_webhook_event WHERE event_id='evt_image_before_writeback'`)
		testdb.Exec(t, db, `DELETE x FROM official_image_job_toapis x JOIN official_image_job_attempt a ON a.id=x.attempt_id JOIN official_image_job j ON j.id=a.image_job_id WHERE j.tenant_id=? AND j.appid=?`, scope.TenantID, scope.AppID)
		for _, table := range []string{"official_image_job_request", "official_image_job_attempt"} {
			testdb.Exec(t, db, `DELETE x FROM `+table+` x JOIN official_image_job j ON j.id=x.image_job_id WHERE j.tenant_id=? AND j.appid=?`, scope.TenantID, scope.AppID)
		}
		testdb.Exec(t, db, `DELETE FROM oa_model_price WHERE model_id=?`, model.ID)
		testdb.Exec(t, db, `DELETE FROM oa_model WHERE id=?`, model.ID)
		testdb.Exec(t, db, `DELETE FROM oa_credit_entry WHERE tenant_id=?`, scope.TenantID)
		testdb.Exec(t, db, `DELETE FROM oa_credit_wallet WHERE tenant_id=?`, scope.TenantID)
		testdb.Exec(t, db, `DELETE FROM authorizer WHERE appid=? AND tenant_id=?`, scope.AppID, scope.TenantID)
	})
	authorizerID, err := ids.Next(t.Context(), "authorizer")
	if err != nil {
		t.Fatal(err)
	}
	testdb.Exec(t, db, `INSERT INTO authorizer(id,appid,tenant_id,created_at,updated_at) VALUES(?,?,?,NOW(6),NOW(6))`, authorizerID, scope.AppID, scope.TenantID)
	testdb.Exec(t, db, `UPDATE oa_credit_config SET enabled=1,point_value=0.01 WHERE id=-1`)
	_, err = models.SavePrice(t.Context(), 0, oaedit.PriceInput{ModelID: model.ID, EffectiveAt: time.Now().Add(-time.Minute), Enabled: true, Meter: oaedit.ImageCount, PriceRates: oaedit.PriceRates{OutputImageCost: "0.30"}})
	if err != nil {
		t.Fatal(err)
	}
	const actorID = 701
	if _, err := credits.Adjust(t.Context(), aicredit.Adjustment{WorkspaceID: scope.TenantID, ActorID: actorID, RequestKey: "async-image-test-grant", Points: 100, Reason: "test only"}); err != nil {
		t.Fatal(err)
	}
	jobs.Credits = aicredit.NewService(credits, models)
	jobs.Model = func(context.Context) (oaedit.SelectedImageModel, error) {
		return oaedit.SelectedImageModel{ID: model.ID, Name: model.Name, Model: "gpt-image-2", Platform: "toapis", WebhookConfigured: true, ProviderID: 1, BaseURL: base, Key: "test-only", Markup: "1", Spec: oaedit.ImageSpec{Width: 2, Height: 3}, Meter: oaedit.ImageCount}, nil
	}
	var submitted atomic.Int64
	const taskID = "tsk_image_before_writeback"
	const callback = "https://open.example.com/callback/toapis"
	var previous string
	if err := db.QueryRow("SELECT config_value FROM system_config WHERE config_key=?", platformsetting.KeyToAPIsCallbackURL).Scan(&previous); err != nil {
		t.Fatal(err)
	}
	const setCallback = "UPDATE system_config SET config_value=? WHERE config_key=?"
	testdb.Exec(t, db, setCallback, callback, platformsetting.KeyToAPIsCallbackURL)
	t.Cleanup(func() { testdb.Exec(t, db, setCallback, previous, platformsetting.KeyToAPIsCallbackURL) })
	jobs.ToAPIsCallback = platformsetting.NewRepository(db, nil).ToAPIsCallback
	task := oaedit.ToAPIsImageTask{ID: taskID, State: "completed", BillingStatus: "settled", ResultURL: "https://example.com/result.png", Usage: json.RawMessage(`{"charge_type":"per_request","requests":1}`)}
	jobs.QueryToAPIs = func(context.Context, int64, string, []byte, string) (oaedit.ToAPIsImageTask, error) {
		return oaedit.ToAPIsImageTask{}, fmt.Errorf("the verified receipt should win over polling")
	}
	jobs.SubmitToAPIs = func(ctx context.Context, _ oaedit.SelectedImageModel, request oaedit.ToAPIsImageRequest) (oaedit.ToAPIsImageTask, error) {
		submitted.Add(1)
		var prompt, savedCallback string
		var external sql.NullString
		var held int64
		err := db.QueryRowContext(ctx, `SELECT r.prompt,x.task_id,e.held,x.callback_url FROM official_image_job j
		 JOIN official_image_job_request r ON r.image_job_id=j.id JOIN official_image_job_attempt a ON a.active_job_id=j.id
		 JOIN official_image_job_toapis x ON x.attempt_id=a.id JOIN oa_credit_entry e ON e.id=j.credit_id
		 WHERE j.tenant_id=? AND j.request_key=?`, scope.TenantID, in.RequestID).Scan(&prompt, &external, &held, &savedCallback)
		if request.CallbackURL != callback || savedCallback != callback {
			t.Errorf("callback sent=%q stored=%q, want %q", request.CallbackURL, savedCallback, callback)
		}
		if err != nil || !strings.HasSuffix(prompt, "\n\n"+in.Prompt) || request.Prompt != prompt || external.Valid || held != *in.Points {
			t.Errorf("unexpected pre-submit snapshot: prompt=%q sent=%q task=%v held=%d error=%v", prompt, request.Prompt, external, held, err)
		}
		for range 2 {
			if err := jobs.ReceiveToAPIsWebhook(ctx, 1, "evt_image_before_writeback", task); err != nil {
				return oaedit.ToAPIsImageTask{}, err
			}
		}
		return oaedit.ToAPIsImageTask{ID: taskID, State: "pending"}, nil
	}
	job, err := jobs.Start(t.Context(), scope, actorID, in)
	if err != nil {
		t.Fatal(err)
	}
	var attemptID int64
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		err := db.QueryRow(`SELECT attempt_id FROM official_image_job_toapis WHERE task_id=?`, taskID).Scan(&attemptID)
		if err == nil {
			break
		}
		if err != sql.ErrNoRows || time.Now().After(deadline) {
			t.Fatalf("task write-back: %v", err)
		}
	}
	duplicate, err := jobs.Start(t.Context(), scope, actorID, in)
	if err != nil || duplicate.ID != job.ID || submitted.Load() != 1 {
		t.Fatalf("duplicate job=%+v submits=%d err=%v", duplicate, submitted.Load(), err)
	}
	testdb.Exec(t, db, `UPDATE official_image_job SET deadline_at=DATE_SUB(NOW(), INTERVAL 1 SECOND) WHERE id=?`, job.ID)
	testdb.Exec(t, db, `UPDATE oa_credit_entry SET deadline_at=? WHERE id=?`, time.Now().Add(-time.Second).Unix(), job.creditID)
	if err := credits.Expire(t.Context(), scope.TenantID); err != nil {
		t.Fatal(err)
	}
	pending, err := jobs.Get(t.Context(), scope, job.ID)
	if err != nil || pending.State != imageRunning {
		t.Fatalf("expired async job=%+v err=%v", pending, err)
	}
	var pic bytes.Buffer
	if err := png.Encode(&pic, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatal(err)
	}
	entered, resume := make(chan struct{}), make(chan struct{})
	var downloads atomic.Int64
	jobs.DownloadToAPIs = func(ctx context.Context, _ string) ([]byte, error) {
		if downloads.Add(1) != 1 {
			return nil, fmt.Errorf("duplicate image download")
		}
		close(entered)
		select {
		case <-resume:
			return pic.Bytes(), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	testdb.Exec(t, db, `UPDATE official_image_job_attempt SET next_poll_at=NOW(3) WHERE id=?`, attemptID)
	done := make(chan error, 1)
	go func() {
		stats, err := jobs.Reconcile(t.Context(), 5)
		if err == nil && stats.Succeeded != 1 {
			err = fmt.Errorf("image reconciliation: %+v", stats)
		}
		done <- err
	}()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("failed before download: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("download did not start")
	}
	err = jobs.ApplyToAPIsResult(t.Context(), attemptID, task)
	close(resume)
	if firstErr := <-done; err != nil || firstErr != nil {
		t.Fatalf("concurrent results: %v / %v", firstErr, err)
	}
	result, err := jobs.Get(t.Context(), scope, job.ID)
	if err != nil || result.State != imageSucceeded || result.AssetID == 0 || result.ChargedPoints != *in.Points || downloads.Load() != 1 {
		t.Fatalf("result=%+v downloads=%d err=%v", result, downloads.Load(), err)
	}
}
