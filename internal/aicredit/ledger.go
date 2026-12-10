package aicredit

import "context"

type LedgerItem struct {
	ID             int64  `json:"id,string"`
	Kind           string `json:"kind"`
	Operation      string `json:"operation"`
	Change         int64  `json:"change,string"`
	AvailableAfter int64  `json:"available_after,string"`
	RecordedAt     int64  `json:"recorded_at"`
}

type LedgerCursor struct {
	ID         int64 `json:"id,string"`
	RecordedAt int64 `json:"recorded_at"`
}

type LedgerPage struct {
	Items []LedgerItem  `json:"items"`
	Total int64         `json:"total"`
	Next  *LedgerCursor `json:"next"`
}

func (r *Repository) ListLedger(ctx context.Context, workspaceID int64, filter string, before LedgerCursor, limit int) (LedgerPage, error) {
	page := LedgerPage{Items: make([]LedgerItem, 0, limit)}
	where := " WHERE tenant_id=? AND state IN (?,?)"
	args := []any{workspaceID, Settled, Released}
	switch filter {
	case "gain":
		where += " AND kind='adjust' AND points>0"
	case "spend":
		where += " AND kind='run' AND points>0"
	}
	if err := r.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM oa_credit_entry"+where, args...).Scan(&page.Total); err != nil {
		return page, err
	}
	if before.ID != 0 {
		where += " AND (updated_at<? OR (updated_at=? AND id<?))"
		args = append(args, before.RecordedAt, before.RecordedAt, before.ID)
	}
	rows, err := r.db.QueryContext(ctx, `SELECT id,kind,operation,points,available_after,updated_at FROM oa_credit_entry`+
		where+" ORDER BY updated_at DESC,id DESC LIMIT ?", append(args, limit+1)...)
	if err != nil {
		return page, err
	}
	defer rows.Close() //nolint:errcheck // Read-only query.
	for rows.Next() {
		if len(page.Items) == limit {
			last := page.Items[limit-1]
			page.Next = &LedgerCursor{ID: last.ID, RecordedAt: last.RecordedAt}
			break
		}
		var item LedgerItem
		if err := rows.Scan(&item.ID, &item.Kind, &item.Operation, &item.Change, &item.AvailableAfter, &item.RecordedAt); err != nil {
			return page, err
		}
		if item.Kind == "run" {
			item.Change = -item.Change
		}
		page.Items = append(page.Items, item)
	}
	return page, rows.Err()
}
