package userapi

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/aicredit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/projectmcp"
)

var writingKey = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func writingRequest(raw json.RawMessage) (oaedit.Request, string, error) {
	var in struct {
		Operation, Instruction, Title, Selection, Direction string
		Blocks                                              []oaedit.Block
		Key                                                 string `json:"request_id"`
	}
	if json.Unmarshal(raw, &in) != nil || !writingKey.MatchString(in.Key) || !slices.Contains([]string{"write", "continue", "compose", "review", "format"}, in.Operation) {
		return oaedit.Request{}, "", mcpWorkspaceError{400, "请核对写作操作及请求编号"}
	}
	req := oaedit.Request{Platform: true, Operation: in.Operation, Title: in.Title, Instruction: in.Instruction, Selection: in.Selection, Direction: in.Direction, Blocks: in.Blocks}
	if err := oaedit.Validate(req); err != nil {
		return req, "", mcpWorkspaceError{400, err.Error()}
	}
	return req, in.Key, nil
}

// Only the configured platform Agent and its metered run may generate text.
// The result is a suggestion. A separate article edit is required to save it.
func (a *API) runMCPWriting(ctx context.Context, p projectmcp.PendingAction) (any, error) {
	req, key, err := writingRequest(p.Arguments)
	if err != nil {
		return nil, err
	}
	if a.deps.OfficialAI == nil || a.deps.OfficialAICredits == nil {
		return nil, mcpWorkspaceError{503, "写作助手或计费服务暂不可用"}
	}
	ctx, cancel := context.WithTimeout(ctx, oaedit.TotalTimeout)
	defer cancel()
	op := req.Operation
	if op == "compose" {
		op = "write"
	}
	role, _ := oaedit.RoleForOperation(op)
	actor, err := a.deps.OfficialAI(ctx, role)
	if err != nil {
		return nil, mcpWorkspaceError{503, "请管理员核对写作角色、提示词和模型配置"}
	}
	charge := aicredit.RunRequest{Selected: &actor.Selected, WorkspaceID: p.Actor.TenantID, ActorID: p.Actor.UserID, AppID: p.AppID, Key: key, Request: req}
	var formatter *oaedit.AgentRuntime
	if req.Operation == "compose" {
		charge.StageModels = map[string]oaedit.SelectedModel{"write": actor.Selected}
		formatRole, _ := oaedit.RoleForOperation("format")
		f, e := a.deps.OfficialAI(ctx, formatRole)
		if e == nil {
			formatter = &f
			charge.StageModels["format"] = f.Selected
		} else if !errors.Is(e, oaedit.ErrAgentInactive) {
			return nil, e
		}
	}
	run, err := a.deps.OfficialAICredits.Prepare(ctx, charge)
	if err != nil {
		switch {
		case errors.Is(err, aicredit.ErrInsufficient):
			return nil, mcpWorkspaceError{402, err.Error()}
		case errors.Is(err, aicredit.ErrDuplicate), errors.Is(err, aicredit.ErrAlreadyStarted):
			return nil, mcpWorkspaceError{409, err.Error()}
		default:
			return nil, err
		}
	}
	agent := oaedit.NewAgentWithPrompts(run, actor.Prompts)
	if req.Operation == "compose" {
		var f *oaedit.Agent
		if formatter != nil {
			f = oaedit.NewAgentWithPrompts(run, formatter.Prompts)
		}
		agent = oaedit.NewComposeAgent(agent, f)
	}
	events := []oaedit.Event{}
	err = agent.Run(ctx, req, func(event oaedit.Event) error {
		if event.Type != "reasoning" {
			events = append(events, event)
		}
		return nil
	})
	if err = errors.Join(err, run.Finish(ctx)); err != nil {
		return nil, err
	}
	credit, err := run.CreditResult(ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{"events": events, "credit": credit}, nil
}
