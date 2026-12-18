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

func TestTextStageChecksStartWindowBeforeCall(t *testing.T) {
	now := time.Now()
	v := oaedit.PriceVersion{ID: 17, PriceInput: oaedit.PriceInput{ModelID: 3, Enabled: true, EffectiveAt: now.Add(-time.Minute),
		Meter: oaedit.TextToken, RatedAt: oaedit.RateStart, Tiers: []oaedit.PriceTier{
			{PriceRates: oaedit.PriceRates{InputMissCost: "1", InputHitCost: "1", OutputCost: "1"}, Date: "2000-01-01"},
		}}}
	model := oaedit.SelectedModel{ID: 3, Markup: "1", BillingLimits: oaedit.BillingLimits{InputLimit: 1000, OutputLimit: 1000}}
	run := &Run{service: NewService(NewRepository(testdb.Open(t), nil), nil), enabled: true, entry: Entry{WorkspaceID: 940123},
		steps: []pricedStep{{name: "write", model: model, version: v}}}
	err := run.StreamStage(t.Context(), "write", "", "", nil)
	if !errors.Is(err, oaedit.ErrPriceUnavailable) || run.next != 0 {
		t.Fatalf("unpriced stage advanced to %d: %v", run.next, err)
	}
}

func TestBillableRunUsesPriceAndSettles(t *testing.T) {
	prompts := oaedit.PromptSnapshot{Persona: "test", Work: "test", Skills: map[string]string{"continue": "test"}, Fragments: map[string]string{"common": "test", "output_continue": "test"}}
	ctx := t.Context()
	db := testdb.Open(t)
	ids := testdb.IDGen(t, db, "oa_model", "oa_model_price", "oa_credit_wallet", "oa_credit_entry", "oa_ai_usage", "oa_ai_model_access")
	const workspace = 940103
	const role oaedit.AgentRole = -902102
	var calls atomic.Int32
	var interrupt atomic.Bool
	var exhaust atomic.Bool
	var free atomic.Bool
	upstreamStopped := make(chan struct{}, 1)
	started := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var request struct {
			Model      string          `json:"model"`
			Max        int64           `json:"max_tokens"`
			Completion int64           `json:"max_completion_tokens"`
			Options    map[string]bool `json:"stream_options"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Model != "model-test" || request.Max != 0 || request.Completion != 0 || request.Options["include_usage"] == free.Load() {
			t.Errorf("request must ask for usage without a token limit: %+v, %v", request, err)
		}
		if exhaust.Load() {
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"正文开头\"}}]}\n\n"+
				"data: {\"choices\":[{\"delta\":{\"content\":\""+strings.Repeat("x", 8000)+"\"}}]}\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			upstreamStopped <- struct{}{}
			return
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
		testdb.Exec(t, db, "DELETE FROM oa_ai_usage WHERE tenant_id=?", workspace)
		testdb.Exec(t, db, "DELETE FROM oa_ai_model_access WHERE tenant_id=?", workspace)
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
		t.Fatalf("a missing model must not call upstream: %v, %d", err, calls.Load())
	}
	selected, err := models.SelectionForAgent(ctx, role)
	if err != nil {
		t.Fatal(err)
	}
	in.Selected = &selected
	chat := in
	chat.Request = oaedit.Request{Operation: "chat", Instruction: "给两个思路"}
	if _, err := service.Prepare(ctx, chat); !errors.Is(err, ErrInsufficient) || calls.Load() != 0 {
		t.Fatalf("chat without credits must not call upstream: %v, %d", err, calls.Load())
	}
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
	if wallet, err := credits.Balance(ctx, workspace); err != nil || wallet != (Balance{Available: 10}) {
		t.Fatalf("prepare must leave the balance unfrozen: %+v, %v", wallet, err)
	}
	testdb.Exec(t, db, "UPDATE oa_model_selection SET model_id=NULL WHERE id=?", role)
	testdb.Exec(t, db, "UPDATE oa_model SET markup=3,billing_output_limit=1 WHERE id=?", item.ID)
	testdb.Exec(t, db, "UPDATE oa_credit_config SET enabled=0 WHERE id=-1")
	if err = oaedit.NewAgentWithPrompts(run, prompts).Run(ctx, in.Request, func(oaedit.Event) error { return nil }); err != nil {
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
	testdb.Exec(t, db, "UPDATE oa_credit_config SET enabled=1 WHERE id=-1")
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
	if err = oaedit.NewAgentWithPrompts(run, prompts).Run(ctx, in.Request, func(oaedit.Event) error { return nil }); err != nil || calls.Load() != 2 {
		t.Fatalf("the running task must use its pinned price: %v, %d", err, calls.Load())
	}
	if err = run.Finish(ctx); err != nil {
		t.Fatal(err)
	}
	got, err = credits.Balance(ctx, workspace)
	if err != nil || got != (Balance{Available: 4, Charged: 6}) {
		t.Fatalf("wallet after a pinned price change = %+v, %v", got, err)
	}
	if _, err = credits.Adjust(ctx, Adjustment{WorkspaceID: workspace, ActorID: 3, RequestKey: "top-up", Points: 6, Reason: "测试"}); err != nil {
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
		result <- oaedit.NewAgentWithPrompts(run, prompts).Run(runCtx, in.Request, func(event oaedit.Event) error {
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
	testdb.Exec(t, db, "UPDATE oa_credit_entry SET deadline_at=? WHERE id=?", time.Now().Add(-time.Second).Unix(), run.ID())
	settled := make(chan error, 2)
	go func() { settled <- run.Finish(runCtx) }()
	go func() { settled <- credits.Expire(ctx, workspace) }()
	for range 2 {
		if err := <-settled; err != nil {
			t.Fatal(err)
		}
	}
	entry, err := credits.Entry(ctx, workspace, run.ID())
	if err != nil || entry.State != Settled || entry.Points != 1 || len(entry.Stages) != 1 || entry.Stages[0].Usage == nil || entry.Stages[0].Usage.Output != 3 ||
		clientID == "" || entry.Stages[0].ClientRequestID != clientID {
		t.Fatalf("interrupted request must settle the received reasoning once: %+v, %v", entry, err)
	}
	got, err = credits.Balance(ctx, workspace)
	if err != nil || got != (Balance{Available: 9, Charged: 7}) {
		t.Fatalf("settled wallet = %+v, %v", got, err)
	}
	var source, cost string
	var output int64
	if err := db.QueryRow(`SELECT source,cost,output_tokens FROM oa_ai_usage WHERE credit_id=?`, run.ID()).Scan(&source, &cost, &output); err != nil ||
		source != "estimated" || cost != "0.00002400000000" || output != 3 {
		t.Fatalf("cancellation usage: source=%s cost=%s output=%d err=%v", source, cost, output, err)
	}

	interrupt.Store(false)
	free.Store(true)
	testdb.Exec(t, db, "UPDATE oa_credit_config SET enabled=0 WHERE id=-1")
	in.Key = "92950bbb-aa5e-4549-ab4b-ca4981b6ecae"
	freeRun, err := service.Prepare(ctx, in)
	if err != nil || freeRun == nil || freeRun.ID() != 0 {
		t.Fatalf("prepare with billing off: %v", err)
	}
	testdb.Exec(t, db, "UPDATE oa_credit_config SET enabled=1 WHERE id=-1")
	if err := oaedit.NewAgentWithPrompts(freeRun, prompts).Run(ctx, in.Request, func(oaedit.Event) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := freeRun.Finish(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT source,cost,output_tokens FROM oa_ai_usage WHERE run_key=? AND credit_id IS NULL`, in.Key).Scan(&source, &cost, &output); err != nil ||
		source != "official" || cost != "0.02000000000000" || output != 1000 {
		t.Fatalf("untallied usage: source=%s cost=%s output=%d err=%v", source, cost, output, err)
	}
	logs, total, err := models.ListModelAccess(ctx, oaedit.AccessFilter{From: time.Now().Add(-time.Hour), Until: time.Now().Add(time.Hour), State: "success", Request: in.Key, Limit: 10})
	if err != nil || total != 1 || len(logs) != 1 || logs[0].WorkspaceID != workspace || logs[0].RequestBody != "" || logs[0].ResponseBody != "" {
		t.Fatalf("access list: %+v, total=%d err=%v", logs, total, err)
	}
	detail, err := models.ModelAccessDetail(ctx, logs[0].ID)
	if err != nil || !strings.Contains(detail.RequestBody, "补一段") || !strings.Contains(detail.ResponseBody, "[DONE]") {
		t.Fatalf("bad access detail %v", err)
	}
	var stored string
	if err := db.QueryRow("SELECT payload_enc FROM oa_ai_model_access WHERE id=?", logs[0].ID).Scan(&stored); err != nil || strings.Contains(stored, "补一段") || strings.Contains(stored, "[DONE]") {
		t.Fatalf("unencrypted access log: %v", err)
	}
	if _, err := service.Prepare(ctx, in); !errors.Is(err, ErrAlreadyStarted) {
		t.Fatalf("replay after enabling: %v", err)
	}
	if _, err = credits.Adjust(ctx, Adjustment{WorkspaceID: workspace, ActorID: 3, RequestKey: "leave-two", Points: -7, Reason: "测试"}); err != nil {
		t.Fatal(err)
	}
	in.Key = "38e211af-e169-4121-9fd7-05d87d96850f"
	run, err = service.Prepare(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	free.Store(false)
	exhaust.Store(true)
	limited, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var emitted string
	err = run.Stream(limited, "system", "user", func(delta oaedit.ModelDelta) error { emitted += delta.Content; return nil })
	var failure *oaedit.StageError
	if !errors.As(err, &failure) || failure.Code != "credits_insufficient" || emitted != "正文开头" {
		t.Fatalf("stream must stop at the balance and retain its prefix: %q, %v", emitted, err)
	}
	select {
	case <-upstreamStopped:
	case <-limited.Done():
		t.Fatal("upstream request did not stop")
	}
	if got, err = credits.Balance(ctx, workspace); err != nil || got != (Balance{Frozen: 2, Charged: 7}) {
		t.Fatalf("shortfall must hold the payable points until settlement: %+v, %v", got, err)
	}
	if err = run.Finish(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err = credits.Balance(ctx, workspace); err != nil || got != (Balance{Charged: 9}) {
		t.Fatalf("settlement must debit only the payable points: %+v, %v", got, err)
	}

	if _, err = credits.Adjust(ctx, Adjustment{WorkspaceID: workspace, ActorID: 3, RequestKey: "official-shortfall", Points: 2, Reason: "测试"}); err != nil {
		t.Fatal(err)
	}
	in.Key = "7e5f45b1-6a20-42ae-957d-6525fd4d1bf9"
	run, err = service.Prepare(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	exhaust.Store(false)
	err = oaedit.NewAgentWithPrompts(run, prompts).Run(ctx, in.Request, func(oaedit.Event) error { return nil })
	if !errors.As(err, &failure) || failure.Code != "credits_insufficient" {
		t.Fatalf("the final official usage should stop the run if the balance cannot cover it: %v", err)
	}
	for range 2 {
		if err = run.Finish(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got, err = credits.Balance(ctx, workspace); err != nil || got != (Balance{Charged: 11}) {
		t.Fatalf("final usage must debit the remaining points once: %+v, %v", got, err)
	}
	if err := db.QueryRow(`SELECT source,cost,output_tokens FROM oa_ai_usage WHERE credit_id=?`, run.ID()).Scan(&source, &cost, &output); err != nil ||
		source != "official" || cost != "0.02000000000000" || output != 1000 {
		t.Fatalf("capped billing must retain official usage and cost: source=%s cost=%s output=%d err=%v", source, cost, output, err)
	}

	t.Run("assistant tool rounds settle once before waiting", func(t *testing.T) {
		if _, err := credits.Adjust(ctx, Adjustment{WorkspaceID: workspace, ActorID: 3, RequestKey: "assistant-topup", Points: 100, Reason: "test"}); err != nil {
			t.Fatal(err)
		}
		in.Key = "7e5f45b1-6a20-42ae-957d-6525fd4d1bed"
		in.Request = oaedit.Request{Operation: "chat", Instruction: "查看资料", Assistant: &oaedit.AssistantInput{Conversation: "c", Article: "a", Revision: "v"}}
		r, err := service.Prepare(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		before := calls.Load()
		for range 2 {
			if err := r.Stream(ctx, "test", "{}", func(oaedit.ModelDelta) error { return nil }); err != nil {
				t.Fatal(err)
			}
		}
		if err := r.Finish(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err = service.Prepare(ctx, in); !errors.Is(err, ErrAlreadyStarted) {
			t.Fatal(err)
		}
		entry, err := credits.Entry(ctx, workspace, r.ID())
		if err != nil || entry.State != Settled || len(entry.Stages) != 2 || entry.Points != 6 || calls.Load()-before != 2 {
			t.Fatalf("rounds=%d points=%d calls=%d err=%v", len(entry.Stages), entry.Points, calls.Load()-before, err)
		}
	})
}

func TestImageQuoteAndSettlementAtomicallyUsePinnedPrice(t *testing.T) {
	ctx := t.Context()
	db := testdb.Open(t)
	ids := testdb.IDGen(t, db, "oa_model", "oa_model_price", "oa_credit_wallet", "oa_credit_entry", "oa_ai_usage")
	const workspaceID = 940106
	box, err := secretbox.New(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	const endpoint = "http://127.0.0.1:42672/v1"
	models := oaedit.NewModelRepository(db, ids, box, endpoint, nil, "")
	model, err := models.Create(ctx, oaedit.ModelSettingsInput{Name: "图片计费", Model: "image-billing-test", Endpoint: endpoint, Markup: "1.5", APIKey: "test-only"})
	if err != nil {
		t.Fatal(err)
	}
	testdb.Exec(t, db, "UPDATE oa_credit_config SET enabled=1,point_value=0.01 WHERE id=-1")
	t.Cleanup(func() {
		testdb.Exec(t, db, "UPDATE oa_credit_config SET enabled=0 WHERE id=-1")
		testdb.Exec(t, db, "DELETE FROM oa_model_price WHERE model_id=?", model.ID)
		testdb.Exec(t, db, "DELETE FROM oa_model WHERE id=?", model.ID)
		testdb.Exec(t, db, "DELETE FROM oa_credit_entry WHERE tenant_id=?", workspaceID)
		testdb.Exec(t, db, "DELETE FROM oa_ai_usage WHERE tenant_id=?", workspaceID)
		testdb.Exec(t, db, "DELETE FROM oa_credit_wallet WHERE tenant_id=?", workspaceID)
	})
	spec := oaedit.ImageSpec{Width: 1024, Height: 1024, Quality: "medium"}
	input := oaedit.PriceInput{ModelID: model.ID, EffectiveAt: time.Now().Add(-time.Minute), Enabled: true,
		Meter: oaedit.ImageCount, PriceRates: oaedit.PriceRates{OutputImageCost: "0.20"}}
	version, err := models.SavePrice(ctx, 0, input)
	if err != nil {
		t.Fatal(err)
	}
	repo := NewRepository(db, ids)
	service := NewService(repo, models)
	if _, err := repo.Adjust(ctx, Adjustment{WorkspaceID: workspaceID, ActorID: 3, RequestKey: "image-credit", Points: 100, Reason: "测试"}); err != nil {
		t.Fatal(err)
	}
	quote, err := service.QuoteImage(ctx, model.ID, spec)
	if err != nil || quote.Points != 30 || !quote.Exact {
		t.Fatalf("quote = %+v, %v", quote, err)
	}
	request := ImageBegin{Spec: spec, ConfirmedPoints: quote.Points, BeginInput: BeginInput{
		WorkspaceID: workspaceID, ActorID: 2, ModelID: model.ID, AppID: "wx-test", ModelName: model.Name,
		Deadline: time.Now().Add(time.Minute), RequestKey: "image-job-1", Fingerprint: "same-image", Operation: "generate_cover",
	}}
	entry, err := service.BeginImage(ctx, request)
	if err != nil || len(entry.Stages) != 1 || entry.Held != 30 {
		t.Fatalf("hold = %+v, %v", entry, err)
	}
	input.OutputImageCost = "0.30"
	if _, err := models.SavePrice(ctx, version.ID, input); err != nil {
		t.Fatal(err)
	}
	if duplicate, err := service.BeginImage(ctx, request); !errors.Is(err, ErrAlreadyStarted) || duplicate.ID != entry.ID {
		t.Fatalf("duplicate = %+v, %v", duplicate, err)
	}
	finish := ImageFinish{WorkspaceID: workspaceID, EntryID: entry.ID, Usage: &oaedit.ImageUsage{OutputImages: 1}, RequestID: "sample-req"}
	for range 2 {
		if err := service.FinishImage(ctx, finish); err != nil {
			t.Fatal(err)
		}
	}
	ledger, err := service.ImageCreditEntry(ctx, workspaceID, entry.ID)
	if err != nil || ledger.Points != 30 || ledger.State != Settled || ledger.Stages[0].Quote.OutputImageCost != "0.20" {
		t.Fatalf("settlement = %+v, %v", ledger, err)
	}
	request.RequestKey = "image-job-2"
	if _, err := service.BeginImage(ctx, request); !errors.Is(err, ErrQuoteChanged) {
		t.Fatalf("changed quote = %v", err)
	}
	request.ConfirmedPoints = 45
	entry, err = service.BeginImage(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	usageRun, err := service.StartImageUsage(ctx, 940105, workspaceID, request.ActorID, request.AppID, request.Operation, request.Deadline,
		oaedit.SelectedImageModel{ID: model.ID, Model: model.Model, Markup: model.Markup, Spec: spec, Meter: oaedit.ImageCount}, entry)
	if err != nil {
		t.Fatal(err)
	}
	if err := usageRun.Finish(ctx, oaedit.GeneratedImage{RequestID: "not-delivered", Usage: &oaedit.ImageUsage{OutputImages: 1}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	var cost string
	if err := db.QueryRow(`SELECT cost FROM oa_ai_usage WHERE credit_id=?`, entry.ID).Scan(&cost); err != nil || cost != "0.30000000000000" {
		t.Fatalf("provider expense persist before failed delivery: cost=%s err=%v", cost, err)
	}
	if err := service.FinishImage(ctx, ImageFinish{WorkspaceID: workspaceID, EntryID: entry.ID}); err != nil {
		t.Fatal(err)
	}
	wallet, err := repo.Balance(ctx, workspaceID)
	if err != nil || wallet != (Balance{Available: 70, Charged: 30}) {
		t.Fatalf("wallet = %+v, %v", wallet, err)
	}
}
