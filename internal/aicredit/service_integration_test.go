//go:build integration

package aicredit

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/secretbox"
)

func TestBillableRunUsesPriceAndSettles(t *testing.T) {
	ctx := t.Context()
	db := testdb.Open(t)
	ids := testdb.IDGen(t, db, "oa_model", "oa_model_price", "oa_credit_wallet", "oa_credit_entry")
	const workspace = 940103
	const role oaedit.AgentRole = -902102
	var calls atomic.Int32
	var interrupt atomic.Bool
	started := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var request struct {
			Model string `json:"model"`
			Max   int64  `json:"max_tokens"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Model != "model-test" || request.Max != 2000 {
			t.Errorf("request must use the Agent model and its output cap: %+v, %v", request, err)
		}
		if interrupt.Load() {
			w.Header().Set("X-Request-ID", "interrupted-request")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"核对上文\"}}]}\n\n")
			w.(http.Flusher).Flush()
			started <- r.Header.Get("X-Client-Request-Id")
			<-r.Context().Done()
			return
		}
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"生成正文\"}}]}\n\n"+
			"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":6000,\"completion_tokens\":1000}}\n\ndata: [DONE]\n\n")
	}))
	defer upstream.Close()
	box, err := secretbox.New(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	models := oaedit.NewModelRepository(db, ids, box, upstream.URL, nil, "")
	item, err := models.Create(ctx, oaedit.ModelSettingsInput{Name: "计费测试模型", Model: "model-test", Endpoint: upstream.URL, Markup: "1.5", APIKey: "test-key",
		BillingLimits: &oaedit.BillingLimits{InputLimit: 8000, OutputLimit: 2000, OutputField: "max_tokens"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testdb.Exec(t, db, "DELETE FROM oa_model_selection WHERE id=?", role)
		testdb.Exec(t, db, "DELETE FROM oa_model_price WHERE model_id=?", item.ID)
		testdb.Exec(t, db, "DELETE FROM oa_model WHERE id=?", item.ID)
		testdb.Exec(t, db, "DELETE FROM oa_credit_entry WHERE tenant_id=?", workspace)
		testdb.Exec(t, db, "DELETE FROM oa_credit_wallet WHERE tenant_id=?", workspace)
		testdb.Exec(t, db, "UPDATE oa_credit_config SET enabled=0,model_id=0,input_limit=0,output_limit=0,output_field='' WHERE id=-1")
	})
	testdb.Exec(t, db, "UPDATE oa_credit_config SET enabled=1,point_value=0.01,model_id=0,input_limit=0,output_limit=0,output_field='' WHERE id=-1")
	if err = models.BindModel(ctx, role, item.ID); err != nil {
		t.Fatal(err)
	}
	rates := oaedit.PriceRates{InputMissCost: "2", InputHitCost: "0.5", OutputCost: "8"}
	priceInput := oaedit.PriceInput{ModelID: item.ID, EffectiveAt: time.Now().Add(-time.Minute), PriceRates: rates, Enabled: true}
	price, err := models.SavePrice(ctx, 0, priceInput)
	if err != nil {
		t.Fatal(err)
	}
	credits := NewRepository(db, ids)
	service := NewService(credits, models)
	in := RunRequest{WorkspaceID: workspace, ActorID: 2, AppID: "wx-test", Key: "ed36ce49-b9ce-4152-9010-424a897e92c9",
		Request: oaedit.Request{Operation: "continue", Title: "标题", Instruction: "补一段"}}
	testdb.Exec(t, db, "UPDATE oa_model SET billing_input_limit=0 WHERE id=?", item.ID)
	if _, err = service.Prepare(ctx, in); !errors.Is(err, ErrUnavailable) || calls.Load() != 0 {
		t.Fatalf("a model without billing limits must not call upstream: %v, %d", err, calls.Load())
	}
	testdb.Exec(t, db, "UPDATE oa_model SET billing_input_limit=8000 WHERE id=?", item.ID)
	selected, err := models.SelectionForAgent(ctx, role)
	if err != nil {
		t.Fatal(err)
	}
	in.Selected = &selected
	if _, err = service.Prepare(ctx, in); !errors.Is(err, ErrInsufficient) || calls.Load() != 0 {
		t.Fatalf("insufficient must not call upstream: %v, %d", err, calls.Load())
	}
	if _, err = credits.Adjust(ctx, Adjustment{WorkspaceID: workspace, ActorID: 3, RequestKey: "test-credit", Points: 10, Reason: "测试"}); err != nil {
		t.Fatal(err)
	}
	stale, err := credits.Begin(ctx, BeginInput{WorkspaceID: workspace, ActorID: in.ActorID, AppID: in.AppID,
		RequestKey: "expired-unused-credit", Fingerprint: "stale", ModelID: item.ID,
		Markup: "1.5", PointValue: "0.01", Budget: 9, Deadline: time.Now().Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	testdb.Exec(t, db, "UPDATE oa_credit_entry SET deadline_at=? WHERE id=?", time.Now().Unix()-1, stale.ID)
	run, err := service.Prepare(ctx, in)
	if err != nil || run == nil {
		t.Fatalf("prepare: %v", err)
	}
	testdb.Exec(t, db, "UPDATE oa_model_selection SET model_id=NULL WHERE id=?", role)
	testdb.Exec(t, db, "UPDATE oa_model SET markup=3,billing_output_limit=1 WHERE id=?", item.ID)
	if err = oaedit.NewAgent(run).Run(ctx, in.Request, func(oaedit.Event) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err = run.Finish(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := credits.Balance(ctx, workspace)
	if err != nil || got != (Balance{Available: 7, Charged: 3}) {
		t.Fatalf("wallet = %+v, %v", got, err)
	}
	testdb.Exec(t, db, "UPDATE oa_model_selection SET model_id=? WHERE id=?", item.ID, role)
	testdb.Exec(t, db, "UPDATE oa_model SET markup=1.5,billing_output_limit=2000 WHERE id=?", item.ID)
	if _, err = service.Prepare(ctx, in); !errors.Is(err, ErrAlreadyStarted) || calls.Load() != 1 {
		t.Fatalf("duplicate was not deduplicated: %v, %d", err, calls.Load())
	}

	in.Key = "22f13c7c-0f47-4e18-8e07-630d7465578b"
	run, err = service.Prepare(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	risingPrice := priceInput
	risingPrice.OutputCost = "80"
	if _, err = models.SavePrice(ctx, price.ID, risingPrice); err != nil {
		t.Fatal(err)
	}
	var stageErr *oaedit.StageError
	if err = oaedit.NewAgent(run).Run(ctx, in.Request, func(oaedit.Event) error { return nil }); !errors.As(err, &stageErr) || stageErr.Code != "price_changed" || calls.Load() != 1 {
		t.Fatalf("price changed after reservation: %v, %d", err, calls.Load())
	}
	if err = run.Finish(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = models.SavePrice(ctx, price.ID, priceInput); err != nil {
		t.Fatal(err)
	}

	interrupt.Store(true)
	in.Key = "ae031869-adbe-4b41-890e-fdc923d759a7"
	run, err = service.Prepare(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	result := make(chan error, 1)
	reasoning := make(chan struct{}, 1)
	go func() {
		result <- oaedit.NewAgent(run).Run(runCtx, in.Request, func(event oaedit.Event) error {
			if event.Type == "reasoning" && event.Text == "核对上文" {
				reasoning <- struct{}{}
			}
			return nil
		})
	}()
	var clientID string
	select {
	case clientID = <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("upstream did not start")
	}
	select {
	case <-reasoning:
	case <-time.After(3 * time.Second):
		t.Fatal("upstream did not stream reasoning")
	}
	cancel()
	if err = <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation: %v", err)
	}
	if err = run.Finish(runCtx); err != nil {
		t.Fatal(err)
	}
	entry, err := credits.Entry(ctx, workspace, run.ID())
	if err != nil || entry.State != Released || entry.Points != 0 || len(entry.Stages) != 1 || entry.Stages[0].Usage != nil ||
		clientID == "" || entry.Stages[0].ClientRequestID != clientID {
		t.Fatalf("interrupted request must release the hold and preserve missing usage: %+v, %v", entry, err)
	}
	got, err = credits.Balance(ctx, workspace)
	if err != nil || got != (Balance{Available: 7, Charged: 3}) {
		t.Fatalf("released wallet = %+v, %v", got, err)
	}
}
