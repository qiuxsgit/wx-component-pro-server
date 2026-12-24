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
	Enabled    bool   `json:"enabled"`
	PointValue string `json:"point_value"`
}

type Adjustment struct {
	WorkspaceID int64
	ActorID     int64
	RequestKey  string `json:"request_key"`
	Points      int64  `json:"points,string"`
	Reason      string `json:"reason"`
}

type BeginInput struct {
	WorkspaceID    int64
	ActorID        int64
	RequestKey     string
	Fingerprint    string
	AppID          string
	ModelID        int64
	ModelName      string
	Operation      string
	PointValue     string
	Markup         string
	Budget         int64
	RequireBalance bool
	Deadline       time.Time
	Stage          *Stage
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
	AsyncImage      int                  `json:"async_image,omitempty"`
	Operation       string               `json:"operation"`
	StartedAt       time.Time            `json:"started_at"`
	FinishedAt      *time.Time           `json:"finished_at,omitempty"`
	PriceVersion    *oaedit.PriceVersion `json:"price_snapshot,omitempty"`
	Quote           oaedit.PriceQuote    `json:"quote"`
	ModelID         int64                `json:"model_id,string,omitempty"`
	ModelName       string               `json:"model_name,omitempty"`
	Markup          string               `json:"markup,omitempty"`
	ServiceTier     string               `json:"service_tier,omitempty"`
	ClientRequestID string               `json:"client_request_id,omitempty"`
	RequestID       string               `json:"request_id,omitempty"`
	Usage           *oaedit.TokenUsage   `json:"usage"`
	UsageSource     string               `json:"usage_source,omitempty"`
	ImageSpec       *oaedit.ImageSpec    `json:"image_spec,omitempty"`
	ImageUsage      *oaedit.ImageUsage   `json:"image_usage,omitempty"`
	NeedsReview     bool                 `json:"needs_review,omitempty"`
	BalanceLimited  bool                 `json:"balance_limited,omitempty"`
}

type StageUsage struct {
	Release     bool               `json:"release,omitempty"`
	Index       int                `json:"index"`
	Usage       oaedit.TokenUsage  `json:"usage"`
	ImageUsage  *oaedit.ImageUsage `json:"image_usage,omitempty"`
	ServiceTier string             `json:"service_tier,omitempty"`
}
