package aicredit

import (
	"context"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

func (r *Repository) updateTextHold(ctx context.Context, workspaceID, entryID int64, index int,
	receipt usageReceipt, result oaedit.UsageResult, finished, needsReview bool) (points int64, shortfall bool, err error) {
	err = r.changeEntry(ctx, workspaceID, entryID, func(entry *Entry, wallet *Balance) error {
		if entry.State != Running || index != len(entry.Stages)-1 || index < 0 {
			return ErrState
		}
		stage := &entry.Stages[index]
		stage.Usage, stage.UsageSource = receipt.text, receipt.source
		if receipt.quote.VersionID != 0 {
			stage.Quote = receipt.quote
		}
		if finished {
			stage.FinishedAt, stage.NeedsReview = &receipt.finished, needsReview
			stage.RequestID, stage.ServiceTier = result.RequestID, result.ServiceTier
		}
		shortfall = stage.BalanceLimited
		if needsReview {
			return nil
		}
		var err error
		points, err = entryPoints(entry)
		if err != nil {
			return err
		}
		available := wallet.Available
		// Once stopped for insufficient balance, a later top-up cannot increase this run's charge.
		if shortfall {
			available = 0
		}
		change := min(points-entry.Held, available)
		shortfall = shortfall || points-entry.Held > available
		if change == 0 && !finished && !shortfall {
			return errEntryUnchanged
		}
		stage.BalanceLimited = shortfall
		entry.Held += change
		wallet.Frozen += change
		wallet.Available -= change
		entry.AvailableAfter = wallet.Available
		return nil
	})
	return points, shortfall, err
}
