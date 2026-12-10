package aicredit

import (
	"errors"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

var (
	ErrInsufficient = errors.New("工作空间 AI 点数不足")
	ErrDuplicate    = errors.New("该请求编号已用于其他操作")
	ErrNotFound     = errors.New("AI 额度记录不存在")
	ErrState        = errors.New("当前记录状态不支持此操作")
	ErrInput        = errors.New("请填写有效的 AI 额度信息")
)

type State string

const (
	Running  State = "running"
	Pending  State = "pending"
	Settled  State = "settled"
	Released State = "released"
)

type Balance struct {
	Available int64 `json:"available,string"`
	Frozen    int64 `json:"frozen,string"`
	Charged   int64 `json:"charged,string"`
}

type Config struct {
	Enabled     bool   `json:"enabled"`
	PointValue  string `json:"point_value"`
	ModelID     int64  `json:"model_id,string"`
	InputLimit  int64  `json:"input_limit"`
	OutputLimit int64  `json:"output_limit"`
	OutputField string `json:"output_field"`
}

type Adjustment struct {
	WorkspaceID int64
	ActorID     int64
	RequestKey  string `json:"request_key"`
	Points      int64  `json:"points,string"`
	Reason      string `json:"reason"`
}

type BeginInput struct {
	WorkspaceID int64
	ActorID     int64
	RequestKey  string
	Fingerprint string
	AppID       string
	ModelID     int64
	ModelName   string
	Operation   string
	PointValue  string
	Markup      string
	Budget      int64
	Deadline    time.Time
}

type Entry struct {
	ID             int64   `json:"id,string"`
	WorkspaceID    int64   `json:"workspace_id,string"`
	ActorID        int64   `json:"actor_id,string"`
	Kind           string  `json:"kind"`
	Operation      string  `json:"operation"`
	AppID          string  `json:"appid"`
	ModelID        int64   `json:"model_id,string"`
	ModelName      string  `json:"model_name"`
	Markup         string  `json:"markup"`
	PointValue     string  `json:"point_value"`
	State          State   `json:"state"`
	Held           int64   `json:"held,string"`
	Points         int64   `json:"points,string"`
	AvailableAfter int64   `json:"available_after,string"`
	Stages         []Stage `json:"stages"`
	Reason         string  `json:"reason"`
	ReconciledBy   int64   `json:"reconciled_by,string"`
	DeadlineAt     int64   `json:"deadline_at"`
	CreatedAt      int64   `json:"created_at"`
	UpdatedAt      int64   `json:"updated_at"`

	requestKey  string
	fingerprint string
}

type Stage struct {
	Operation       string             `json:"operation"`
	StartedAt       time.Time          `json:"started_at"`
	Quote           oaedit.PriceQuote  `json:"quote"`
	ClientRequestID string             `json:"client_request_id,omitempty"`
	RequestID       string             `json:"request_id,omitempty"`
	Usage           *oaedit.TokenUsage `json:"usage"`
	NeedsReview     bool               `json:"needs_review,omitempty"`
}

type StageUsage struct {
	Index int               `json:"index"`
	Usage oaedit.TokenUsage `json:"usage"`
}
