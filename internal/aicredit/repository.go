package aicredit

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

type Repository struct {
	db  *sql.DB
	ids *idgen.Generator
}

func NewRepository(db *sql.DB, ids *idgen.Generator) *Repository {
	return &Repository{db: db, ids: ids}
}

func (r *Repository) Config(ctx context.Context) (Config, error) {
	var config Config
	err := r.db.QueryRowContext(ctx, "SELECT enabled,point_value FROM oa_credit_config WHERE id=-1").
		Scan(&config.Enabled, &config.PointValue)
	if errors.Is(err, sql.ErrNoRows) {
		return Config{PointValue: "0"}, nil
	}
	return config, err
}

func (r *Repository) Balance(ctx context.Context, workspaceID int64) (Balance, error) {
	var wallet Balance
	err := r.db.QueryRowContext(ctx, "SELECT available,frozen,charged FROM oa_credit_wallet WHERE tenant_id=?", workspaceID).
		Scan(&wallet.Available, &wallet.Frozen, &wallet.Charged)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return wallet, err
}

const entrySelect = `SELECT id,tenant_id,actor_id,kind,operation,appid,model_id,model_name,markup,point_value,
	state,held,points,available_after,stages,reason,reconciled_by,deadline_at,created_at,updated_at,request_key,fingerprint FROM oa_credit_entry`

func scanEntry(row interface{ Scan(...any) error }) (Entry, error) {
	var entry Entry
	var stages []byte
	err := row.Scan(&entry.ID, &entry.WorkspaceID, &entry.ActorID, &entry.Kind, &entry.Operation, &entry.AppID, &entry.ModelID,
		&entry.ModelName, &entry.Markup, &entry.PointValue, &entry.State, &entry.Held, &entry.Points, &entry.AvailableAfter,
		&stages, &entry.Reason, &entry.ReconciledBy, &entry.DeadlineAt, &entry.CreatedAt, &entry.UpdatedAt, &entry.requestKey, &entry.fingerprint)
	if errors.Is(err, sql.ErrNoRows) {
		return entry, ErrNotFound
	}
	if err == nil {
		err = json.Unmarshal(stages, &entry.Stages)
	}
	return entry, err
}

func (r *Repository) Entry(ctx context.Context, workspaceID, entryID int64) (Entry, error) {
	return scanEntry(r.db.QueryRowContext(ctx, entrySelect+" WHERE tenant_id=? AND id=?", workspaceID, entryID))
}

// walletWrite keeps all mutating operations in the same lock order, wallet then entry.
func (r *Repository) walletWrite(ctx context.Context, workspaceID int64, create bool, write func(*sql.Tx, *Balance) error) error {
	return r.walletWriteTx(ctx, workspaceID, create, write, nil)
}

func (r *Repository) walletWriteTx(ctx context.Context, workspaceID int64, create bool, write func(*sql.Tx, *Balance) error, after func(*sql.Tx) error) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // Commit closes the transaction.
	if create {
		id, err := r.ids.Next(ctx, "oa_credit_wallet")
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO oa_credit_wallet (id,tenant_id) VALUES (?,?)
			ON DUPLICATE KEY UPDATE tenant_id=oa_credit_wallet.tenant_id`, id, workspaceID); err != nil {
			return err
		}
	}
	var wallet Balance
	err = tx.QueryRowContext(ctx, "SELECT available,frozen,charged FROM oa_credit_wallet WHERE tenant_id=? FOR UPDATE", workspaceID).
		Scan(&wallet.Available, &wallet.Frozen, &wallet.Charged)
	if err != nil {
		return err
	}
	original := wallet
	if err = write(tx, &wallet); err != nil {
		return err
	}
	if wallet != original {
		_, err = tx.ExecContext(ctx, "UPDATE oa_credit_wallet SET available=?,frozen=?,charged=? WHERE tenant_id=?",
			wallet.Available, wallet.Frozen, wallet.Charged, workspaceID)
		if err != nil {
			return err
		}
	}
	if after != nil {
		if err := after(tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (r *Repository) insertEntry(ctx context.Context, tx *sql.Tx, entry *Entry) error {
	return r.ids.Insert(ctx, "oa_credit_entry", func(id int64) error {
		entry.ID = id
		now := time.Now().Unix()
		entry.CreatedAt, entry.UpdatedAt = now, now
		if entry.Stages == nil {
			entry.Stages = []Stage{}
		}
		stages, err := json.Marshal(entry.Stages)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO oa_credit_entry
			(id,tenant_id,actor_id,request_key,fingerprint,kind,operation,appid,model_id,model_name,markup,point_value,
			state,held,points,available_after,stages,reason,deadline_at,created_at,updated_at)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			id, entry.WorkspaceID, entry.ActorID, entry.requestKey, entry.fingerprint, entry.Kind, entry.Operation,
			entry.AppID, entry.ModelID, entry.ModelName, entry.Markup, entry.PointValue, entry.State, entry.Held, entry.Points,
			entry.AvailableAfter, stages, entry.Reason, entry.DeadlineAt, now, now)
		return err
	})
}

func (r *Repository) Adjust(ctx context.Context, in Adjustment) (Entry, error) {
	in.Reason = strings.TrimSpace(in.Reason)
	if in.WorkspaceID <= 0 || in.ActorID <= 0 || in.Points == 0 || in.RequestKey == "" || len(in.RequestKey) > 64 ||
		in.Reason == "" || utf8.RuneCountInString(in.Reason) > 255 {
		return Entry{}, ErrInput
	}
	var entry Entry
	err := r.walletWrite(ctx, in.WorkspaceID, true, func(tx *sql.Tx, wallet *Balance) error {
		existing, err := scanEntry(tx.QueryRowContext(ctx, entrySelect+" WHERE tenant_id=? AND request_key=?", in.WorkspaceID, in.RequestKey))
		if err == nil {
			if existing.Kind != "adjust" || existing.ActorID != in.ActorID || existing.Points != in.Points || existing.Reason != in.Reason {
				return ErrDuplicate
			}
			entry = existing
			return nil
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		if in.Points < -wallet.Available {
			return ErrInsufficient
		}
		if in.Points > math.MaxInt64-wallet.Available-wallet.Frozen {
			return ErrAmount
		}
		wallet.Available += in.Points
		entry = Entry{WorkspaceID: in.WorkspaceID, ActorID: in.ActorID, Kind: "adjust", PointValue: "0", Markup: "1",
			State: Settled, Points: in.Points, AvailableAfter: wallet.Available, Reason: in.Reason, requestKey: in.RequestKey}
		return r.insertEntry(ctx, tx, &entry)
	})
	return entry, err
}

func (r *Repository) Begin(ctx context.Context, in BeginInput) (Entry, error) {
	return r.beginWith(ctx, in, nil)
}

func (r *Repository) beginWith(ctx context.Context, in BeginInput, write func(*sql.Tx, Entry) error) (Entry, error) {
	if in.WorkspaceID <= 0 || in.ActorID <= 0 || in.ModelID <= 0 || in.Budget < 0 || !in.Deadline.After(time.Now()) ||
		in.RequestKey == "" || len(in.RequestKey) > 64 || in.Fingerprint == "" || len(in.Fingerprint) > 64 {
		return Entry{}, ErrInput
	}
	if _, err := Points(nil, in.Markup, in.PointValue); err != nil {
		return Entry{}, err
	}
	var entry Entry
	err := r.walletWriteTx(ctx, in.WorkspaceID, true, func(tx *sql.Tx, wallet *Balance) error {
		existing, err := scanEntry(tx.QueryRowContext(ctx, entrySelect+" WHERE tenant_id=? AND request_key=?", in.WorkspaceID, in.RequestKey))
		if err == nil {
			if existing.Kind != "run" || existing.ActorID != in.ActorID || existing.AppID != in.AppID || existing.fingerprint != in.Fingerprint {
				return ErrDuplicate
			}
			entry = existing
			return ErrAlreadyStarted
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		if in.Budget > wallet.Available || in.RequireBalance && wallet.Available == 0 {
			return ErrInsufficient
		}
		wallet.Available -= in.Budget
		wallet.Frozen += in.Budget
		entry = Entry{WorkspaceID: in.WorkspaceID, ActorID: in.ActorID, Kind: "run", Operation: in.Operation, AppID: in.AppID,
			ModelID: in.ModelID, ModelName: in.ModelName, Markup: in.Markup, PointValue: in.PointValue,
			State: Running, Held: in.Budget, AvailableAfter: wallet.Available, DeadlineAt: in.Deadline.Unix(),
			requestKey: in.RequestKey, fingerprint: in.Fingerprint}
		if in.Stage != nil {
			entry.Stages = []Stage{*in.Stage}
		}
		if err := r.insertEntry(ctx, tx, &entry); err != nil {
			return err
		}
		if write != nil {
			return write(tx, entry)
		}
		return nil
	}, nil)
	return entry, err
}

var ErrAlreadyStarted = errors.New("该 AI 操作已提交")
var errEntryUnchanged = errors.New("AI 额度记录未变更")

func (r *Repository) changeEntry(ctx context.Context, workspaceID, entryID int64, change func(*Entry, *Balance) error) error {
	return r.changeEntryTx(ctx, workspaceID, entryID, func(_ *sql.Tx, entry *Entry, wallet *Balance) error {
		return change(entry, wallet)
	})
}

func (r *Repository) changeEntryTx(ctx context.Context, workspaceID, entryID int64, change func(*sql.Tx, *Entry, *Balance) error) error {
	return r.walletWrite(ctx, workspaceID, false, func(tx *sql.Tx, wallet *Balance) error {
		entry, err := scanEntry(tx.QueryRowContext(ctx, entrySelect+" WHERE tenant_id=? AND id=? FOR UPDATE", workspaceID, entryID))
		if err != nil {
			return err
		}
		if err = change(tx, &entry, wallet); errors.Is(err, errEntryUnchanged) {
			return nil
		} else if err != nil {
			return err
		}
		stages, err := json.Marshal(entry.Stages)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE oa_credit_entry SET state=?,held=?,points=?,available_after=?,stages=?,
			reason=?,reconciled_by=?,updated_at=? WHERE tenant_id=? AND id=?`,
			entry.State, entry.Held, entry.Points, entry.AvailableAfter, stages, entry.Reason, entry.ReconciledBy, time.Now().Unix(), workspaceID, entryID)
		return err
	})
}

func (r *Repository) Stage(ctx context.Context, workspaceID, entryID int64, stage Stage) (int, error) {
	var index int
	err := r.changeEntry(ctx, workspaceID, entryID, func(entry *Entry, _ *Balance) error {
		if entry.State != Running || entry.DeadlineAt <= time.Now().Unix() {
			return ErrState
		}
		index = len(entry.Stages)
		entry.Stages = append(entry.Stages, stage)
		return nil
	})
	return index, err
}

func (r *Repository) SaveUsage(ctx context.Context, workspaceID, entryID int64, index int, result oaedit.UsageResult, needsReview bool) error {
	return r.storePricedUsage(ctx, workspaceID, entryID, index, result, needsReview, time.Time{}, nil, "")
}

func (r *Repository) storePricedUsage(ctx context.Context, workspaceID, entryID int64, index int, result oaedit.UsageResult, needsReview bool, finished time.Time, quote *oaedit.PriceQuote, source string) error {
	return r.changeEntry(ctx, workspaceID, entryID, func(entry *Entry, _ *Balance) error {
		if index < 0 || index >= len(entry.Stages) {
			return ErrState
		}
		if entry.State != Running {
			return errEntryUnchanged
		}
		stage := &entry.Stages[index]
		stage.RequestID = result.RequestID
		stage.Usage = result.Usage
		stage.UsageSource = source
		stage.ServiceTier = result.ServiceTier
		if !finished.IsZero() {
			stage.FinishedAt = &finished
		}
		if quote != nil && quote.VersionID != 0 {
			stage.Quote = *quote
		}
		stage.NeedsReview = needsReview
		if !result.Started {
			stage.Usage = &oaedit.TokenUsage{}
		}
		return nil
	})
}

func settle(entry *Entry, wallet *Balance, points int64) error {
	if points-entry.Held > wallet.Available {
		return ErrInsufficient
	}
	if points > math.MaxInt64-wallet.Charged {
		return ErrAmount
	}
	wallet.Available += entry.Held - points
	wallet.Frozen -= entry.Held
	wallet.Charged += points
	entry.Points, entry.AvailableAfter = points, wallet.Available
	entry.State = Settled
	if points == 0 {
		entry.State = Released
	}
	return nil
}

func entryPoints(entry *Entry) (int64, error) {
	calls := make([]Charge, 0, len(entry.Stages))
	for _, stage := range entry.Stages {
		if stage.NeedsReview {
			return 0, ErrState
		}
		calls = append(calls, Charge{Price: stage.Quote.PriceRates, Usage: stage.Usage,
			ImageUsage: stage.ImageUsage, Meter: stage.Quote.Meter, Markup: stage.Markup})
	}
	return Points(calls, entry.Markup, entry.PointValue)
}

func (r *Repository) Finish(ctx context.Context, workspaceID, entryID int64) error {
	return r.changeEntry(ctx, workspaceID, entryID, func(entry *Entry, wallet *Balance) error {
		if entry.State != Running {
			return errEntryUnchanged
		}
		points, err := entryPoints(entry)
		if n := len(entry.Stages); n > 0 && entry.Stages[n-1].BalanceLimited {
			if err != nil {
				points, err = entry.Held, nil
			}
			points = min(points, entry.Held)
		}
		if err != nil || points > entry.Held || points > math.MaxInt64-wallet.Charged {
			entry.State = Pending
			return nil
		}
		return settle(entry, wallet, points)
	})
}

func (r *Repository) Reconcile(ctx context.Context, workspaceID, entryID, adminID int64, reason string, usage []StageUsage) error {
	reason = strings.TrimSpace(reason)
	if adminID <= 0 || reason == "" || utf8.RuneCountInString(reason) > 255 {
		return ErrInput
	}
	return r.changeEntryTx(ctx, workspaceID, entryID, func(tx *sql.Tx, entry *Entry, wallet *Balance) error {
		if err := reconcileEntry(entry, wallet, adminID, reason, usage); err != nil {
			return err
		}
		for _, verified := range usage {
			// A wallet release does not change the supplier's reported usage.
			if verified.Release {
				continue
			}
			if err := syncReconciledUsage(ctx, tx, entry, verified.Index); err != nil {
				return err
			}
		}
		return nil
	})
}

func reconcileEntry(entry *Entry, wallet *Balance, adminID int64, reason string, usage []StageUsage) error {
	if entry.State != Pending {
		return ErrState
	}
	for _, verified := range usage {
		i := verified.Index
		if i < 0 || i >= len(entry.Stages) || !entry.Stages[i].NeedsReview {
			return ErrInput
		}
		stage := &entry.Stages[i]
		if verified.Release {
			if len(usage) != 1 || len(entry.Stages) != 1 || stage.ImageSpec == nil || verified.ImageUsage != nil {
				return ErrInput
			}
			stage.NeedsReview = false
			entry.Reason, entry.ReconciledBy = reason, adminID
			return settle(entry, wallet, 0)
		}
		if (stage.ImageSpec != nil) != (verified.ImageUsage != nil) {
			return ErrInput
		}
		if image := verified.ImageUsage; image != nil {
			if stage.PriceVersion == nil || image.InputImages != 0 || image.OutputImages != 1 || stage.PriceVersion.Meter == oaedit.ImageToken && image.ImageOutput <= 0 {
				return ErrInput
			}
		}
		stage.Usage = &verified.Usage
		if verified.ServiceTier != "" {
			stage.ServiceTier = verified.ServiceTier
		}
		if stage.PriceVersion != nil {
			finished := stage.StartedAt
			if stage.FinishedAt != nil {
				finished = *stage.FinishedAt
			}
			var err error
			if stage.ImageSpec != nil {
				stage.Usage, stage.ImageUsage = nil, verified.ImageUsage
				stage.Quote, err = imageUsageQuote(*stage.PriceVersion, *stage.ImageSpec, stage.StartedAt, finished, stage.ServiceTier, stage.ImageUsage)
			} else {
				stage.Quote, err = actualTextQuote(*stage.PriceVersion, stage.StartedAt, finished,
					oaedit.UsageResult{Usage: stage.Usage, ServiceTier: stage.ServiceTier})
			}
			if err != nil {
				return err
			}
		}
		stage.NeedsReview = false
		stage.UsageSource = "reconciled"
	}
	points, err := entryPoints(entry)
	if err != nil {
		return err
	}
	if len(entry.Stages) == 1 && entry.Stages[0].ImageSpec != nil {
		points = min(points, entry.Held)
	}
	entry.Reason, entry.ReconciledBy = reason, adminID
	return settle(entry, wallet, points)
}

// List exposes a workspace's credit activity with a stable version order.
func (r *Repository) List(ctx context.Context, workspaceID int64, kind string, limit, offset int) ([]Entry, int64, error) {
	where := " WHERE tenant_id=?"
	args := []any{workspaceID}
	if kind != "" {
		where += " AND kind=?"
		args = append(args, kind)
	}
	var total int64
	if err := r.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM oa_credit_entry"+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := r.db.QueryContext(ctx, entrySelect+where+" ORDER BY created_at DESC,id DESC LIMIT ? OFFSET ?", append(args, limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close() //nolint:errcheck // Read-only query.
	items := make([]Entry, 0)
	for rows.Next() {
		item, err := scanEntry(rows)
		if err != nil {
			return nil, 0, err
		}
		items = append(items, item)
	}
	return items, total, rows.Err()
}

func (r *Repository) checkRequest(ctx context.Context, workspaceID, actorID int64, appID, key, fingerprint string) (Entry, error) {
	entry, err := scanEntry(r.db.QueryRowContext(ctx, entrySelect+" WHERE tenant_id=? AND request_key=?", workspaceID, key))
	if err != nil {
		return entry, err
	}
	if entry.Kind != "run" || entry.ActorID != actorID || entry.AppID != appID || entry.fingerprint != fingerprint {
		return Entry{}, ErrDuplicate
	}
	return entry, ErrAlreadyStarted
}

// Expire reclaims operations left behind by a stopped process and settles reported usage.
func (r *Repository) Expire(ctx context.Context, workspaceID int64) error {
	rows, err := r.db.QueryContext(ctx, `SELECT e.id FROM oa_credit_entry e
		WHERE e.tenant_id=? AND e.state=? AND e.deadline_at<=?
		AND COALESCE(JSON_EXTRACT(e.stages,'$[0].async_image'),0)=0
		ORDER BY e.deadline_at LIMIT 20`, workspaceID, Running, time.Now().Unix())
	if err != nil {
		return err
	}
	defer rows.Close() //nolint:errcheck // Read-only query.
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		if err := r.Finish(ctx, workspaceID, id); err != nil {
			return err
		}
	}
	return nil
}
