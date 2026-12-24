// Package imagejob owns generation and settlement. Callers retain article ownership.
package imagejob

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/aicredit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

var (
	ErrPrompt  = errors.New("请配置生图提示词")
	ErrStorage = errors.New("文件服务不可用")
	requestKey = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
)

type Service struct {
	DB      *sql.DB
	IDs     *idgen.Generator
	Models  *oaedit.ModelRepository
	Credits *aicredit.Service
	Storage func(context.Context) (Storage, error)
	Binding func(context.Context, int64, string) (string, error)
}

type Input struct {
	WorkspaceID int64  `json:"workspace_id,string"`
	AppID       string `json:"app_id"`
	ActorID     int64  `json:"actor_id,string"`
	Purpose     string `json:"purpose"`
	Prompt      string `json:"prompt"`
	RequestID   string `json:"request_id"`
	QuoteID     string `json:"quote_id"`
	Points      *int64 `json:"points,string"`
	JobID       int64  `json:"job_id,string"`
}

type Quote struct {
	aicredit.ImageQuote
	ModelName string `json:"model_name"`
	QuoteID   string `json:"quote_id"`
}

type Status struct {
	ID      int64  `json:"id,string"`
	State   string `json:"state"`
	Frozen  int64  `json:"frozen_points,string"`
	Charged int64  `json:"charged_points,string"`
	Pending bool   `json:"billing_pending"`
	Failure string `json:"error,omitempty"`
	File    *File  `json:"file,omitempty"`
}

// No credentials or portable URLs in a durable request.
type snapshot struct {
	Model                              oaedit.SelectedImageModel
	Digest                             []byte
	Binding, Origin, Operation, Prompt string
	Deadline                           time.Time
	Usage                              aicredit.ImageUsageSnapshot
}

type outcome struct {
	File             *File
	Failure          string
	Finish           aicredit.ImageFinish
	CostUSD, Credits string
	UsageReported    bool
}

type job struct {
	ID, WorkspaceID, ActorID, CreditID, Revision int64
	AppID, RequestID, Fingerprint, State, TaskID string
	Snapshot                                     snapshot
	Result                                       outcome
}

func hash(fields ...any) string {
	raw, _ := json.Marshal(fields)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func (in Input) fingerprint() string {
	return hash(in.WorkspaceID, in.ActorID, in.AppID, in.Purpose, strings.TrimSpace(in.Prompt))
}

func quoteID(in Input, m oaedit.SelectedImageModel, q aicredit.ImageQuote) string {
	return hash(in.fingerprint(), m.ID, m.ProviderID, m.Model, m.Adapter, m.Spec, m.Markup, q)
}

func (s *Service) binding(ctx context.Context, in Input) (string, error) {
	if in.WorkspaceID <= 0 || in.ActorID <= 0 || in.AppID == "" {
		return "", aicredit.ErrInput
	}
	b, err := s.Binding(ctx, in.WorkspaceID, in.AppID)
	if err != nil {
		return "", err
	}
	if b == "" {
		return "", aicredit.ErrNotFound
	}
	return b, nil
}

func (s *Service) prepare(ctx context.Context, in Input, binding string) (snapshot, Quote, error) {
	var sn snapshot
	var q Quote
	prompt := strings.TrimSpace(in.Prompt)
	if prompt == "" || len(prompt) > 2400 || (in.Purpose != "cover" && in.Purpose != "body") {
		return sn, q, aicredit.ErrInput
	}
	m, err := s.Models.ImageModel(ctx)
	if err != nil {
		return sn, q, err
	}
	store, err := s.Storage(ctx)
	if err != nil {
		return sn, q, ErrStorage
	}
	fragments, err := s.Models.ImageFragments(ctx)
	if err != nil {
		return sn, q, err
	}
	prefix := fragments["image_"+in.Purpose]
	if strings.TrimSpace(prefix) == "" {
		return sn, q, ErrPrompt
	}
	sn.Prompt = prefix + "\n\n" + prompt
	if m.Meter == oaedit.ImageToken && int64(len(sn.Prompt)) > m.InputTokens {
		return sn, q, aicredit.ErrInput
	}
	sn.Operation = "generate_image"
	if in.Purpose == "cover" {
		sn.Operation = "generate_cover"
	}
	q.ImageQuote, err = s.Credits.QuoteImage(ctx, m.ID, m.Spec)
	if err != nil {
		return sn, q, err
	}
	if q.Meter != m.Meter {
		return sn, q, aicredit.ErrQuoteChanged
	}
	q.ModelName = m.Name
	q.QuoteID = quoteID(in, m, q.ImageQuote)
	digest := sha256.Sum256([]byte(m.Key))
	sn.Model, sn.Digest, sn.Binding, sn.Origin = m, digest[:], binding, store.Origin()
	sn.Deadline = time.Now().UTC().Add(oaedit.TotalTimeout)
	return sn, q, nil
}

func (s *Service) Quote(ctx context.Context, in Input) (Quote, error) {
	b, err := s.binding(ctx, in)
	if err != nil {
		return Quote{}, err
	}
	_, q, err := s.prepare(ctx, in, b)
	return q, err
}

func (s *Service) Start(ctx context.Context, in Input) (Status, error) {
	b, err := s.binding(ctx, in)
	if err != nil {
		return Status{}, err
	}
	if !requestKey.MatchString(in.RequestID) || in.Points == nil || in.QuoteID == "" || in.JobID != 0 {
		return Status{}, aicredit.ErrInput
	}
	if existing, err := s.lookup(ctx, in, b, true); !errors.Is(err, aicredit.ErrNotFound) {
		return existing, err
	}
	sn, q, err := s.prepare(ctx, in, b)
	if err != nil {
		return Status{}, err
	}
	if q.QuoteID != in.QuoteID || *in.Points != q.Points {
		return Status{}, aicredit.ErrQuoteChanged
	}
	id, err := s.IDs.Next(ctx, "image_job")
	if err != nil {
		return Status{}, err
	}
	begin := aicredit.ImageBegin{BeginInput: aicredit.BeginInput{WorkspaceID: in.WorkspaceID, ActorID: in.ActorID, AppID: in.AppID, ModelID: sn.Model.ID, ModelName: sn.Model.Name,
		RequestKey: in.RequestID, Fingerprint: in.fingerprint(), Operation: sn.Operation, Deadline: sn.Deadline}, Spec: sn.Model.Spec, ConfirmedPoints: q.Points, ConfirmedQuote: &q.ImageQuote}
	entry, err := s.Credits.BeginImageWith(ctx, begin, func(tx *sql.Tx, entry aicredit.Entry) error {
		usage, e := s.Credits.TrackImage(ctx, tx, id, begin, sn.Model, entry)
		if e != nil {
			return e
		}
		sn.Usage = usage
		data, e := json.Marshal(sn)
		if e != nil {
			return e
		}
		_, e = tx.ExecContext(ctx, `INSERT INTO image_job(id,tenant_id,actor_id,appid,request_key,fingerprint,credit_id,state,snapshot,next_at)
   VALUES(?,?,?,?,?,?,?,'queued',?,DATE_ADD(NOW(3),INTERVAL 1 MINUTE))`, id, in.WorkspaceID, in.ActorID, in.AppID, in.RequestID, begin.Fingerprint, entry.ID, data)
		return e
	})
	if errors.Is(err, aicredit.ErrAlreadyStarted) || database.IsDuplicateKey(err, "uk_image_job_request") {
		return s.lookup(ctx, in, b, true)
	}
	if err != nil {
		return Status{}, err
	}
	go s.submit(id)
	return Status{ID: id, State: "running", Frozen: entry.Held}, nil
}

func (s *Service) Query(ctx context.Context, in Input) (Status, error) {
	b, err := s.binding(ctx, in)
	if err != nil {
		return Status{}, err
	}
	if in.JobID <= 0 && !requestKey.MatchString(in.RequestID) {
		return Status{}, aicredit.ErrInput
	}
	return s.lookup(ctx, in, b, false)
}

func (s *Service) lookup(ctx context.Context, in Input, binding string, retry bool) (Status, error) {
	where, arg := "request_key=?", any(in.RequestID)
	if in.JobID > 0 {
		where, arg = "id=?", in.JobID
	}
	j, err := scanJob(s.DB.QueryRowContext(ctx, selectJob+" WHERE tenant_id=? AND actor_id=? AND appid=? AND "+where, in.WorkspaceID, in.ActorID, in.AppID, arg))
	if errors.Is(err, sql.ErrNoRows) {
		return Status{}, aicredit.ErrNotFound
	}
	if err != nil {
		return Status{}, err
	}
	if j.Snapshot.Binding != binding {
		return Status{}, aicredit.ErrNotFound
	}
	if retry && j.Fingerprint != in.fingerprint() {
		return Status{}, aicredit.ErrDuplicate
	}
	out := j.status()
	if j.CreditID != 0 {
		entry, err := s.Credits.ImageCreditEntry(ctx, j.WorkspaceID, j.CreditID)
		if err != nil {
			return Status{}, err
		}
		out.Charged, out.Pending = entry.Points, out.Pending || entry.State == aicredit.Pending
		if entry.State == aicredit.Running || entry.State == aicredit.Pending {
			out.Frozen = entry.Held
		}
	}
	return out, nil
}

func (j job) status() Status {
	out := Status{ID: j.ID, State: j.State}
	switch j.State {
	case "failed", "succeeded":
		out.File, out.Failure = j.Result.File, j.Result.Failure
	case "settling":
		if j.Result.File != nil {
			out.State = "succeeded"
			out.File = j.Result.File
			out.Pending = true
		}
	default:
		out.State = "running"
	}
	return out
}
