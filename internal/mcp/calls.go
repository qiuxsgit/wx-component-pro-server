package mcp

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

type requestIDKey struct{}

type SQLExecutor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

type callRecord struct {
	TokenID, ToolName, ResultCode, RequestID string
	ActorID, DurationMS                      int64
	ObjectID                                 *int64
}

type writeAudit func(SQLExecutor, int64) error
type callAudit func(context.Context, SQLExecutor, callRecord) error

var errAuditUnavailable = errors.New("MCP audit unavailable")

func newCallAudit(db *sql.DB, ids *idgen.Generator) callAudit {
	return func(ctx context.Context, exec SQLExecutor, event callRecord) error {
		if exec == nil {
			exec = db
		}
		return ids.Insert(ctx, "mcp_call_logs", func(id int64) error {
			_, err := exec.ExecContext(ctx, `INSERT INTO mcp_call_logs(id,token_id,actor_id,tool_name,result_code,object_id,request_id,duration_ms,created_at) VALUES(?,?,?,?,?,?,?,?,?)`, id, event.TokenID, event.ActorID, event.ToolName, event.ResultCode, event.ObjectID, event.RequestID, event.DurationMS, time.Now().UTC())
			return err
		})
	}
}

func toolError(err error) (string, string) {
	switch {
	case err == nil:
		return "SUCCESS", ""
	case errors.Is(err, errInvalidArguments), errors.Is(err, oaedit.ErrAssetInput), errors.Is(err, oaedit.ErrAgentInput):
		return "INVALID_ARGUMENT", "请检查工具参数及配置引用"
	case errors.Is(err, oaedit.ErrPriceInput), errors.Is(err, oaedit.ErrPriceOverlap), errors.Is(err, oaedit.ErrModelPrice):
		return "INVALID_ARGUMENT", err.Error()
	case errors.Is(err, oaedit.ErrModelInput):
		return "INVALID_ARGUMENT", "请检查模型和适配器"
	case errors.Is(err, oaedit.ErrPriceConflict):
		return "PRICE_CONFLICT", oaedit.ErrPriceConflict.Error()
	case errors.Is(err, oaedit.ErrPriceNotFound):
		return "NOT_FOUND", oaedit.ErrPriceNotFound.Error()
	case errors.Is(err, oaedit.ErrPriceUnavailable):
		return "PRICE_UNAVAILABLE", "请检查生图适配器、当前计量方式和有效价格"
	case errors.Is(err, oaedit.ErrModelKeyRequired), errors.Is(err, oaedit.ErrModelEndpoint):
		return "MODEL_UNAVAILABLE", "请检查提供商连接和密钥配置"
	case errors.Is(err, oaedit.ErrPromptConflict), errors.Is(err, oaedit.ErrAgentChanged):
		return "VERSION_CONFLICT", "配置已变更，请重新读取后再保存"
	case errors.Is(err, oaedit.ErrAIReferenced):
		return "AI_CONFIG_REFERENCED", "配置仍被 Agent 引用"
	case errors.Is(err, oaedit.ErrPromptMissing):
		return "AI_PROMPT_MISSING", err.Error()
	case errors.Is(err, oaedit.ErrPromptTooLong):
		return "AI_PROMPT_TOO_LONG", "组装后的提示词超过长度限制"
	case errors.Is(err, oaedit.ErrAgentBilling):
		return "AI_AGENT_BILLING_REQUIRED", "请先配置模型计费"
	case errors.Is(err, oaedit.ErrPromptNotFound), errors.Is(err, oaedit.ErrAgentNotFound), errors.Is(err, oaedit.ErrProviderNotFound):
		return "NOT_FOUND", "找不到指定配置"
	case errors.Is(err, oaedit.ErrModelNotFound):
		return "AI_PROVIDER_MODEL_NOT_FOUND", "找不到提供商和模型组合"
	}
	return "TEMPORARILY_UNAVAILABLE", "服务暂时不可用，请稍后重试"
}
