package aicredit

import (
	"context"
	"database/sql"
	"encoding/json"
	"math/big"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

type usageCall struct {
	workspaceID, actorID, creditID, agentID, providerID int64
	appID, runKey, operation, agentName, providerName   string
	model, markup                                       string
	round                                               int
	started, deadline                                   time.Time
}

func (r *Repository) hasUsageRun(ctx context.Context, in RunRequest) (bool, error) {
	var exists bool
	err := r.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM oa_ai_usage
		WHERE tenant_id=? AND actor_id=? AND appid=? AND run_key=?)`, in.WorkspaceID, in.ActorID, in.AppID, in.Key).Scan(&exists)
	return exists, err
}

func (r *Repository) startUsage(ctx context.Context, call usageCall) (int64, error) {
	return r.startUsageWith(ctx, r.db, call)
}

func (r *Repository) startUsageWith(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, call usageCall) (int64, error) {
	var id int64
	err := r.ids.Insert(ctx, "oa_ai_usage", func(next int64) error {
		id = next
		_, err := db.ExecContext(ctx, `INSERT INTO oa_ai_usage
			(id,tenant_id,actor_id,appid,run_key,round_no,operation,credit_id,agent_id,agent_name,provider_id,provider_name,model,markup,started_at,deadline_at)
			VALUES (?,?,?,?,?,?,?,NULLIF(?,0),?,?,?,?,?,NULLIF(?,''),?,?)`,
			id, call.workspaceID, call.actorID, call.appID, call.runKey, call.round, call.operation, call.creditID,
			call.agentID, call.agentName, call.providerID, call.providerName, call.model, call.markup, call.started.UnixMilli(), call.deadline.UnixMilli())
		if database.IsDuplicateKey(err, "uk_oa_ai_usage_run") {
			return ErrAlreadyStarted
		}
		return err
	})
	return id, err
}

type usageReceipt struct {
	finished  time.Time
	requestID string
	source    string
	quote     oaedit.PriceQuote
	text      *oaedit.TokenUsage
	image     *oaedit.ImageUsage
}

const updateUsageRecord = `UPDATE oa_ai_usage SET finished_at=?,request_id=?,source=?,cost=?,input_tokens=?,output_tokens=?,
	cache_hit_tokens=?,cache_miss_tokens=?,reasoning_tokens=?,input_images=?,output_images=?,quote=?`

func (receipt usageReceipt) values() ([]any, error) {
	var input, output, hit, miss, reasoning, inputImages, outputImages *int64
	if text := receipt.text; text != nil {
		output, reasoning = &text.Output, text.Reasoning
		if receipt.source != "estimated" {
			all := text.InputHit + text.InputMiss
			input = &all
			if !text.CacheUnknown {
				hit, miss = &text.InputHit, &text.InputMiss
			}
		}
	}
	if image := receipt.image; image != nil {
		inputImages, outputImages = &image.InputImages, &image.OutputImages
		if image.ImageOutput+image.TextOutput > 0 {
			hits := image.CachedTextInput + image.CachedImageInput
			misses := image.TextInput + image.ImageInput
			in, out := hits+misses, image.TextOutput+image.ImageOutput
			input, output, hit, miss = &in, &out, &hits, &misses
		}
	}
	var cost any
	var quote any
	if receipt.quote.VersionID != 0 {
		encoded, err := json.Marshal(receipt.quote)
		if err != nil {
			return nil, err
		}
		quote = string(encoded)
		if receipt.text != nil || receipt.image != nil {
			units, err := rateUsage(Charge{Price: receipt.quote.PriceRates, Meter: receipt.quote.Meter, Usage: receipt.text, ImageUsage: receipt.image})
			if err == nil {
				cost = new(big.Rat).SetFrac(units, big.NewInt(decimalScale*1_000_000)).FloatString(14)
			}
		}
	}
	requestID := []rune(receipt.requestID)
	return []any{receipt.finished.UnixMilli(), string(requestID[:min(len(requestID), 255)]), receipt.source, cost,
		input, output, hit, miss, reasoning, inputImages, outputImages, quote}, nil
}

func (r *Repository) finishUsageRecord(ctx context.Context, id int64, receipt usageReceipt) error {
	values, err := receipt.values()
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx, updateUsageRecord+` WHERE id=? AND finished_at IS NULL`, append(values, id)...)
	return err
}

func syncReconciledUsage(ctx context.Context, tx *sql.Tx, entry *Entry, round int) error {
	stage := entry.Stages[round]
	finished := stage.StartedAt
	if stage.FinishedAt != nil {
		finished = *stage.FinishedAt
	}
	receipt := usageReceipt{finished: finished, requestID: stage.RequestID, source: "reconciled", quote: stage.Quote, text: stage.Usage, image: stage.ImageUsage}
	values, err := receipt.values()
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, updateUsageRecord+` WHERE credit_id=? AND round_no=?`, append(values, entry.ID, round+1)...)
	return err
}
