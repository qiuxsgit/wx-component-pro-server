package oaedit

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

func validateChat(req Request) error {
	if strings.TrimSpace(req.Instruction) == "" {
		return errors.New("请输入对话内容")
	}
	if req.Cursor != nil && !slices.ContainsFunc(req.Blocks, func(b Block) bool { return b.ID == *req.Cursor }) {
		return errors.New("光标所在段落无效")
	}
	for i, skill := range req.Skills {
		if !slices.Contains([]string{"compose", "write", "rewrite", "continue", "review", "format", "image"}, skill) || slices.Contains(req.Skills[:i], skill) {
			return errors.New("对话技能无效")
		}
	}
	for _, turn := range req.History {
		if strings.TrimSpace(turn.User) == "" && strings.TrimSpace(turn.Reply) == "" {
			return errors.New("对话记录无效")
		}
	}
	return nil
}

func (a *Agent) chat(ctx context.Context, req Request, emit func(Event) error) error {
	var text strings.Builder
	if err := a.stage(ctx, "chat", req, emit, func(s string) error { text.WriteString(s); return nil }); err != nil {
		return err
	}
	var result map[string]string
	invalid := &StageError{"chat", "invalid_output"}
	if err := json.Unmarshal([]byte(text.String()), &result); err != nil {
		return invalid
	}
	switch result["type"] {
	case "reply", "clarify":
		if len(result) != 2 || strings.TrimSpace(result["text"]) == "" {
			return invalid
		}
		return emit(Event{Type: result["type"], Text: result["text"]})
	case "action":
		if len(result) != 3 || !slices.Contains(req.Skills, result["skill"]) || strings.TrimSpace(result["instruction"]) == "" {
			return invalid
		}
		return emit(Event{Type: "action", Skill: result["skill"], Instruction: result["instruction"]})
	default:
		return invalid
	}
}
