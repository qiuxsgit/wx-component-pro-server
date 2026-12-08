package userapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/officialcontent"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

func (a *API) aiCapability(ctx context.Context, draft officialcontent.Capability) officialcontent.Capability {
	if a.deps.OfficialAI == nil || a.deps.OfficialAIPrompts == nil {
		return officialcontent.Capability{Reason: "not_configured"}
	}
	if !draft.Available {
		return draft
	}
	model, err := a.deps.OfficialAI(ctx)
	if err != nil || model == nil {
		return officialcontent.Capability{Reason: "not_configured"}
	}
	return draft
}

func (a *API) registerOfficialAI(g *gin.RouterGroup) {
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
		if !caps.Draft.Available {
			httpx.ErrorL(c, http.StatusForbidden, "公众号草稿权限不可用")
			return
		}
		if a.deps.OfficialAI == nil || a.deps.OfficialAIPrompts == nil {
			httpx.ErrorL(c, http.StatusServiceUnavailable, "公众号 AI 编辑暂未配置")
			return
		}
		var request oaedit.Request
		if err := bindContent(c, &request); err != nil {
			contentError(c, err)
			return
		}
		if err := oaedit.Validate(request); err != nil {
			httpx.ErrorL(c, http.StatusBadRequest, err.Error())
			return
		}
		model, err := a.deps.OfficialAI(c.Request.Context())
		if err != nil {
			httpx.Fail(c, http.StatusServiceUnavailable, "公众号 AI 模型暂不可用", err)
			return
		}
		if model == nil {
			httpx.ErrorL(c, http.StatusServiceUnavailable, "公众号 AI 编辑暂未配置")
			return
		}
		prompts, err := a.deps.OfficialAIPrompts(c.Request.Context())
		if err != nil {
			httpx.Fail(c, http.StatusServiceUnavailable, "公众号 AI 配置暂不可用", err)
			return
		}
		streamOfficialAI(c, oaedit.NewAgentWithPrompts(model, prompts), request, prompts.Versions, 15*time.Second)
	})
}

func streamOfficialAI(c *gin.Context, agent *oaedit.Agent, req oaedit.Request, versions []oaedit.PromptRef, heartbeat time.Duration) {
	started := time.Now()
	ctx, cancel := context.WithTimeout(c.Request.Context(), oaedit.TotalTimeout)
	defer cancel()
	events := make(chan oaedit.Event)
	result := make(chan error, 1)
	go func() {
		result <- agent.Run(ctx, req, func(event oaedit.Event) error {
			select {
			case events <- event:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()

	c.Header("Content-Type", "application/x-ndjson; charset=utf-8")
	c.Header("X-Accel-Buffering", "no")
	encoder := json.NewEncoder(c.Writer)
	write := func(event oaedit.Event) error {
		if err := encoder.Encode(event); err != nil {
			return err
		}
		c.Writer.Flush()
		return nil
	}
	ticker := time.NewTicker(heartbeat)
	defer ticker.Stop()
	stage := req.Operation
	if stage == "draft" {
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
	oplog.SetDetail(c, map[string]any{
		"operation": req.Operation, "stage": stage, "status": outcome,
		"duration_ms": time.Since(started).Milliseconds(), "prompt_versions": versions,
	})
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
	if write(oaedit.Event{Type: "error", Stage: failure.Stage, Code: failure.Code, Message: failure.Error()}) != nil {
		return 499, "cancelled"
	}
	if failure.Code == "timeout" {
		return http.StatusRequestTimeout, failure.Code
	}
	return http.StatusBadGateway, failure.Code
}
