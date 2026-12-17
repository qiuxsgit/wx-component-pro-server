package userapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/aicredit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/officialcontent"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

func (a *API) aiCapability(ctx context.Context) officialcontent.Capability {
	if a.deps.OfficialAIAvailable == nil {
		return officialcontent.Capability{Reason: "not_configured"}
	}
	available, err := a.deps.OfficialAIAvailable(ctx)
	if err != nil || !available {
		return officialcontent.Capability{Reason: "not_configured"}
	}
	return officialcontent.Capability{Available: true}
}

func (a *API) registerOfficialAI(g *gin.RouterGroup) {
	a.reg(g, http.MethodDelete, officialContentPath+"/ai/questions/:task", tenantperm.OfficialContentManage, "oa.ai.cancel", func(c *gin.Context) {
		if c.GetHeader("X-Workspace-Request") != "1" {
			httpx.ErrorL(c, 400, "请在工作台内操作")
			return
		}
		s := assistantSession{scope: fmt.Sprintf("%d:%d:%s", tenantID(c), currentUser(c).ID, c.Param("appid"))}
		finish(c, a.deps.Cache.Del(c.Request.Context(), s.key(c.Param("task"))))
	})
	a.reg(g, http.MethodPost, officialContentPath+"/ai", tenantperm.OfficialContentManage, "oa.ai.edit", func(c *gin.Context) {
		if c.GetHeader("X-Workspace-Request") != "1" {
			httpx.ErrorL(c, http.StatusBadRequest, "请在工作台内操作")
			return
		}
		caps, err := a.deps.OfficialContent.Capabilities(c.Request.Context(), c.Param("appid"))
		if err != nil {
			contentError(c, err)
			return
		}
		var request oaedit.Request
		if err := bindContent(c, &request); err != nil {
			contentError(c, err)
			return
		}
		if request.Materials != nil || request.Turns != nil {
			httpx.ErrorL(c, 400, "资料和问答记录由服务端加载")
			return
		}
		if !caps.Draft.Available && !request.Platform && request.Operation != "compose" {
			httpx.ErrorL(c, http.StatusForbidden, "公众号草稿权限不可用")
			return
		}
		if request.Operation == "draft" {
			httpx.ErrorL(c, http.StatusBadRequest, "生成初稿暂不可用")
			return
		}
		if err := oaedit.Validate(request); err != nil {
			httpx.ErrorL(c, http.StatusBadRequest, err.Error())
			return
		}
		operation := request.Operation
		if operation == "compose" {
			operation = "write"
		}
		role, ok := oaedit.RoleForOperation(operation)
		if !ok {
			httpx.ErrorL(c, http.StatusBadRequest, "不支持的 AI 编辑操作")
			return
		}
		if a.deps.OfficialAI == nil {
			httpx.ErrorL(c, http.StatusServiceUnavailable, "公众号 AI 编辑暂未配置")
			return
		}
		ctx := c.Request.Context()
		agent, err := a.deps.OfficialAI(ctx, role)
		if errors.Is(err, oaedit.ErrAgentInactive) {
			if operation == "chat" {
				httpx.ErrorL(c, http.StatusServiceUnavailable, "对话 Agent 暂未启用，可手动选择技能")
				return
			}
			httpx.ErrorL(c, http.StatusServiceUnavailable, err.Error())
			return
		}
		if err != nil {
			httpx.Fail(c, http.StatusServiceUnavailable, "公众号 AI 配置暂不可用，请联系管理员补齐配置", err)
			return
		}
		if request.Assistant != nil {
			if err = a.prepareAssistant(c, &request, &agent); err != nil {
				httpx.ErrorL(c, 400, err.Error())
				return
			}
		}
		var run *aicredit.Run
		var formatter *oaedit.AgentRuntime
		var stages map[string]oaedit.SelectedModel
		if request.Operation == "compose" {
			formatRole, _ := oaedit.RoleForOperation("format")
			stages = map[string]oaedit.SelectedModel{"write": agent.Selected}
			if resolved, err := a.deps.OfficialAI(ctx, formatRole); err == nil {
				formatter = &resolved
				stages["format"] = resolved.Selected
			} else if !errors.Is(err, oaedit.ErrAgentInactive) {
				httpx.Fail(c, http.StatusServiceUnavailable, "排版配置暂不可用，请联系管理员补齐配置", err)
				return
			}
		}
		if a.deps.OfficialAICredits != nil {
			run, err = a.deps.OfficialAICredits.Prepare(ctx, aicredit.RunRequest{
				Selected: &agent.Selected, StageModels: stages,
				WorkspaceID: tenantID(c), ActorID: currentUser(c).ID, AppID: c.Param("appid"),
				Key: c.GetHeader("X-AI-Run-ID"), Request: request,
			})
			if err != nil {
				if s, ok := request.Tools.(*assistantSession); ok && s.resumeKey != "" {
					if e := s.finishResume(context.WithoutCancel(ctx), false); e != nil {
						httpx.Fail(c, 503, "回答已失效，请重新发起", e)
						return
					}
				}
				officialAIChargeError(c, err)
				return
			}
		}
		if s, ok := request.Tools.(*assistantSession); ok {
			if err := s.finishResume(ctx, true); err != nil {
				if run != nil {
					err = errors.Join(err, run.Finish(ctx))
				}
				httpx.Fail(c, 409, "回答已取消或过期，请重新发起", err)
				return
			}
		}
		model := agent.Model
		if run != nil {
			model = run
		}
		writer := oaedit.NewAgentWithPrompts(model, agent.Prompts)
		if request.Operation == "compose" {
			var formatAgent *oaedit.Agent
			if formatter != nil {
				formatModel := formatter.Model
				if run != nil {
					formatModel = run
				}
				formatAgent = oaedit.NewAgentWithPrompts(formatModel, formatter.Prompts)
			}
			writer = oaedit.NewComposeAgent(writer, formatAgent)
		}
		streamOfficialAI(c, writer, request, &agent, 15*time.Second, run)
	})
}

func officialAIChargeError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, aicredit.ErrInsufficient):
		httpx.ErrorL(c, http.StatusPaymentRequired, err.Error())
	case errors.Is(err, aicredit.ErrAlreadyStarted), errors.Is(err, aicredit.ErrDuplicate):
		httpx.ErrorL(c, http.StatusConflict, err.Error())
	case errors.Is(err, aicredit.ErrInput):
		httpx.ErrorL(c, http.StatusBadRequest, "请刷新编辑器后重新发起 AI 操作")
	case errors.Is(err, aicredit.ErrUnavailable), errors.Is(err, oaedit.ErrPriceUnavailable):
		httpx.ErrorL(c, http.StatusServiceUnavailable, "公众号 AI 计费配置暂不可用")
	default:
		httpx.Fail(c, http.StatusServiceUnavailable, "公众号 AI 额度暂不可用", err)
	}
}

func streamOfficialAI(c *gin.Context, agent *oaedit.Agent, req oaedit.Request, config *oaedit.AgentRuntime, heartbeat time.Duration, run *aicredit.Run) {
	started := time.Now()
	ctx, cancel := context.WithTimeout(c.Request.Context(), oaedit.TotalTimeout)
	defer cancel()
	events := make(chan oaedit.Event)
	result := make(chan error, 1)
	sse := c.GetHeader("Accept") == "text/event-stream"
	showReasoning := sse && c.GetHeader("X-AI-Reasoning") == "1"
	showCredits := run != nil && c.GetHeader("X-AI-Credits") == "1"
	execute := agent.Run
	if sse && (req.Operation == "write" || req.Operation == "continue") {
		execute = agent.RunText
	}
	go func() {
		emit := func(event oaedit.Event) error {
			if event.Type == "reasoning" && !showReasoning {
				return nil
			}
			select {
			case events <- event:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		var err error
		if showCredits {
			run.OnEstimate = func(progress oaedit.CreditProgress) error {
				return emit(oaedit.Event{Type: "credit_estimate", Credit: &progress})
			}
			err = run.OnEstimate(run.InitialProgress())
		}
		if err == nil {
			err = execute(ctx, req, emit)
		}
		if run != nil {
			settleErr := run.Finish(ctx)
			err = errors.Join(err, settleErr)
			if showCredits && ctx.Err() == nil {
				progress, readErr := run.CreditResult(ctx)
				if settleErr != nil {
					progress.Status, progress.Points = "failed", nil
				}
				if progress.Status == "pending_review" && err == nil {
					err = &oaedit.StageError{Code: "credits_pending"}
				}
				err = errors.Join(err, readErr, emit(oaedit.Event{Type: "credit_result", Credit: &progress}))
			}
		}
		result <- err
	}()

	c.Header("Content-Type", "application/x-ndjson; charset=utf-8")
	if sse {
		c.Header("Content-Type", "text/event-stream; charset=utf-8")
		c.Header("Cache-Control", "no-cache")
	}
	c.Header("X-Accel-Buffering", "no")
	encoder := json.NewEncoder(c.Writer)
	write := func(event oaedit.Event) error {
		if sse {
			data, err := json.Marshal(event)
			if err != nil {
				return err
			}
			if _, err := fmt.Fprintf(c.Writer, "data: %s\n\n", data); err != nil {
				return err
			}
		} else if err := encoder.Encode(event); err != nil {
			return err
		}
		c.Writer.Flush()
		return nil
	}
	ticker := time.NewTicker(heartbeat)
	defer ticker.Stop()
	stage := req.Operation
	if stage == "compose" {
		stage = "write"
	}
	var err error
loop:
	for {
		select {
		case <-ctx.Done():
			err = ctx.Err()
			break loop
		case err = <-result:
			break loop
		case event := <-events:
			if event.Type == "stage" {
				stage = event.Stage
			}
			if write(event) != nil {
				err = context.Canceled
				break loop
			}
		case <-ticker.C:
			if write(oaedit.Event{Type: "heartbeat"}) != nil {
				err = context.Canceled
				break loop
			}
		}
	}

	status, outcome := finishOfficialAI(c.Request.Context(), write, err, stage)
	httpx.SetStreamResult(c, status, status*100)
	detail := map[string]any{
		"operation": req.Operation, "stage": stage, "status": outcome,
		"duration_ms": time.Since(started).Milliseconds(),
	}
	if config != nil {
		detail["agent_id"] = config.AgentID
		detail["provider_id"] = config.ProviderID
		detail["model"] = config.UpstreamModel
	}
	if run != nil && run.ID() != 0 {
		detail["credit_run_id"] = run.ID()
	}
	oplog.SetDetail(c, detail)
}

func finishOfficialAI(ctx context.Context, write func(oaedit.Event) error, err error, stage string) (int, string) {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return 499, "cancelled"
	}
	if err == nil {
		if write(oaedit.Event{Type: "done"}) != nil {
			return 499, "cancelled"
		}
		return http.StatusOK, "done"
	}
	var failure *oaedit.StageError
	if !errors.As(err, &failure) {
		failure = &oaedit.StageError{Stage: stage, Code: "provider"}
		if errors.Is(err, context.DeadlineExceeded) {
			failure.Code = "timeout"
		}
	}
	if failure.Stage != "" {
		stage = failure.Stage
	}
	if write(oaedit.Event{Type: "error", Stage: stage, Code: failure.Code, Message: failure.Error()}) != nil {
		return 499, "cancelled"
	}
	if failure.Code == "timeout" {
		return http.StatusRequestTimeout, failure.Code
	}
	return http.StatusBadGateway, failure.Code
}
