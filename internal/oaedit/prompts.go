package oaedit

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

type PromptRef struct {
	PromptID  int64 `json:"prompt_id,string"`
	VersionID int64 `json:"version_id,string"`
}

type PromptSnapshot struct {
	Persona   string
	Work      string
	Rules     []string
	Skills    map[string]string
	Versions  []PromptRef
	Fragments map[string]string
}

func NewAgentWithPrompts(model Model, prompts PromptSnapshot) *Agent {
	prompts.Fragments = maps.Clone(prompts.Fragments)
	prompts.Rules = slices.Clone(prompts.Rules)
	prompts.Skills = maps.Clone(prompts.Skills)
	prompts.Versions = slices.Clone(prompts.Versions)
	return &Agent{model: model, prompts: prompts}
}

var ErrPromptMissing = errors.New("公众号 Agent 缺少必需配置")

func promptRole(stage string) string {
	switch stage {
	case "legacy_format":
		return "format"
	case "compose":
		return "write"
	default:
		return stage
	}
}

func (p PromptSnapshot) systemPrompt(stage string) string {
	parts := []string{p.Fragments["common"], p.Persona, p.Work}
	parts = append(parts, p.Rules...)
	parts = append(parts, p.Fragments["output_"+stage], p.Skills[promptRole(stage)])
	if stage == "chat" {
		parts = append(parts, p.Fragments["chat_actions"])
	}
	return strings.Join(parts, "\n\n")
}

func (p PromptSnapshot) assemble(stage string, req Request, withImages bool) (string, error) {
	role := promptRole(stage)
	if strings.TrimSpace(p.Persona) == "" || strings.TrimSpace(p.Work) == "" || strings.TrimSpace(p.Skills[role]) == "" {
		return "", fmt.Errorf("%w：%s 人设、工作内容或技能", ErrPromptMissing, role)
	}
	keys := []string{"common", "output_" + stage}
	if stage == "chat" {
		keys = append(keys, "chat_actions")
	}
	base := len(keys)
	if stage == "chat" && req.Assistant != nil {
		keys = append(keys, "assistant_questions", "assistant_files")
	}
	if withImages {
		if stage != "chat" {
			keys = append(keys, "writing_image")
		} else if req.CanDeleteText || req.Assistant == nil {
			keys = append(keys, "chat_image")
		}
	}
	if stage == "chat" && req.AttachmentCount > 0 {
		keys = append(keys, "chat_attachment")
	}
	if stage == "compose" && req.Guided != "" {
		keys = append(keys, "guided", "guided_"+req.Guided)
	}
	if stage == "format" {
		if strings.TrimSpace(req.Instruction) == "" && strings.TrimSpace(req.Direction) == "" {
			keys = append(keys, "auto_layout")
		}
		if len(req.ListItems) > 0 {
			keys = append(keys, "layout_list")
		}
	}
	if stage == "continue" && strings.TrimSpace(req.Instruction) == "" {
		keys = append(keys, "auto_continue")
	}
	parts := []string{p.systemPrompt(stage)}
	for i, key := range keys {
		body := p.Fragments[key]
		if strings.TrimSpace(body) == "" {
			return "", fmt.Errorf("%w：%s", ErrPromptMissing, key)
		}
		if i >= base {
			parts = append(parts, body)
		}
	}
	system := strings.Join(parts, "\n\n")
	if utf8.RuneCountInString(system) > 16000 {
		return "", ErrPromptTooLong
	}
	return system, nil
}

// Validate the longest possible request for each distinct output contract before saving or activating.
func validateAgentLength(p PromptSnapshot, role string) error {
	check := func(stage string, req Request, images bool) error {
		_, err := p.assemble(stage, req, images)
		return err
	}
	switch role {
	case "write":
		if err := check("write", Request{}, true); err != nil {
			return err
		}
		if err := check("compose", Request{Guided: "ask"}, true); err != nil {
			return err
		}
		return check("compose", Request{Guided: "write"}, true)
	case "format":
		if err := check("legacy_format", Request{}, false); err != nil {
			return err
		}
		return check("format", Request{ListItems: []int{0}}, false)
	case "chat":
		return check(role, Request{AttachmentCount: 1, Assistant: &AssistantInput{}, CanDeleteText: true}, true)
	default:
		return check(role, Request{}, role == "continue")
	}
}
