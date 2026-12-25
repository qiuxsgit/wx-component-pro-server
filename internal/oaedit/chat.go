package oaedit

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

func validComments(value string) bool {
	return value == "off" || value == "all" || value == "fans"
}

func validateChat(req Request) error {
	if strings.TrimSpace(req.Instruction) == "" && (req.Assistant == nil || req.Assistant.Manual == "") {
		return errors.New("请输入对话内容")
	}
	if req.Settings != nil && !validComments(req.Settings.Comments) {
		return errors.New("留言权限无效")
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
	if req.Tools != nil {
		return a.assistantChat(ctx, req, emit)
	}
	var text strings.Builder
	if err := a.stage(ctx, "chat", req, emit, func(s string) error { text.WriteString(s); return nil }); err != nil {
		return err
	}
	return chatResult(text.String(), req, emit)
}

// DeepSeek 偶尔在完整回复后多写一个 }。只恢复普通回复，不能据此执行操作。
func recoverChatReply(body string, emit func(Event) error) error {
	candidate, ok := strings.CutSuffix(strings.TrimSpace(body), "}")
	var result map[string]string
	if !ok || json.Unmarshal([]byte(candidate), &result) != nil || result["type"] != "reply" {
		return &StageError{"chat", "invalid_output"}
	}
	return emitChatText(result, emit)
}

func emitChatText(result map[string]string, emit func(Event) error) error {
	if len(result) != 2 || strings.TrimSpace(result["text"]) == "" {
		return &StageError{"chat", "invalid_output"}
	}
	return emit(Event{Type: result["type"], Text: result["text"]})
}

func chatResult(body string, req Request, emit func(Event) error) error {
	var raw map[string]any
	invalid := &StageError{"chat", "invalid_output"}
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		return recoverChatReply(body, emit)
	}
	if raw["type"] == "delete_text" {
		var edit ChatDeleteText
		if len(raw) != 3 || json.Unmarshal([]byte(body), &edit) != nil || !edit.valid(req) {
			return invalid
		}
		return emit(Event{Type: "delete_text", ChatDeleteText: &edit})
	}
	if raw["type"] == "image_edit" {
		var edit ChatImageEdit
		if json.Unmarshal([]byte(body), &edit) != nil || !edit.valid(req, len(raw)) {
			return invalid
		}
		return emit(Event{Type: "image_edit", ChatImageEdit: &edit})
	}
	result := make(map[string]string, len(raw))
	for key, value := range raw {
		s, ok := value.(string)
		if !ok {
			return invalid
		}
		result[key] = s
	}
	switch result["type"] {
	case "settings":
		return chatSettings(req, result, emit)
	case "reply", "clarify":
		return emitChatText(result, emit)
	case "action":
		if len(result) != 3 || !slices.Contains(req.Skills, result["skill"]) || strings.TrimSpace(result["instruction"]) == "" {
			return invalid
		}
		return emit(Event{Type: "action", Skill: result["skill"], Instruction: result["instruction"]})
	default:
		return invalid
	}
}

func (edit ChatDeleteText) valid(req Request) bool {
	if !req.CanDeleteText || edit.Block == nil || strings.TrimSpace(edit.Quote) == "" {
		return false
	}
	for _, b := range req.Blocks {
		if b.ID != *edit.Block || b.Kind == "image" || b.Kind == "other" {
			continue
		}
		if req.Cursor != nil && *req.Cursor == b.ID && edit.Quote == req.Selection {
			return true
		}
		first := strings.Index(b.Text, edit.Quote)
		return first >= 0 && first == strings.LastIndex(b.Text, edit.Quote)
	}
	return false
}

func (edit ChatImageEdit) valid(req Request, fields int) bool {
	if edit.Source == nil || !slices.ContainsFunc(req.Blocks, func(b Block) bool {
		return b.ID == *edit.Source && b.Kind == "image"
	}) {
		return false
	}
	if edit.Mode == "replace" {
		return fields == 3 && req.CanReplaceImage
	}
	if fields != 4 || edit.Target == nil || *edit.Source == *edit.Target {
		return false
	}
	if edit.Mode != "swap" && edit.Mode != "before" && edit.Mode != "after" {
		return false
	}
	return slices.ContainsFunc(req.Blocks, func(b Block) bool {
		return b.ID == *edit.Target && (edit.Mode != "swap" || b.Kind == "image")
	})
}

func chatSettings(req Request, result map[string]string, emit func(Event) error) error {
	invalid := &StageError{"chat", "invalid_output"}
	if req.Settings == nil || len(result) < 2 {
		return invalid
	}
	event := Event{Type: "settings"}
	for key, value := range result {
		switch key {
		case "type":
		case "digest":
			if utf8.RuneCountInString(value) > 128 || value != strings.TrimSpace(value) {
				return invalid
			}
			event.Digest = &value
		case "content_source_url":
			if value != "" && !providedSourceURL(req, value) {
				return invalid
			}
			event.ContentSourceURL = &value
		case "comments":
			if !validComments(value) {
				return invalid
			}
			event.Comments = value
		case "cover_prompt":
			if !req.Platform || !slices.Contains(req.Skills, "image") || strings.TrimSpace(value) == "" || len(value) > 2400 {
				return invalid
			}
			event.CoverPrompt = value
		default:
			return invalid
		}
	}
	return emit(event)
}

// 匹配完整链接，避免模型漏掉路径或查询参数。
var chatURL = regexp.MustCompile(`(?i)https?://[^\s<>"“”「」【】（），。；！？、]+`)

func providedSourceURL(req Request, value string) bool {
	u, err := url.Parse(value)
	if err != nil || len(value) > 1024 || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return false
	}
	contains := func(text string) bool {
		for _, link := range chatURL.FindAllString(text, -1) {
			if link == value || strings.TrimRight(link, ".,;!)]'") == value {
				return true
			}
		}
		return false
	}
	return contains(req.Instruction) || slices.ContainsFunc(req.History, func(turn ChatTurn) bool {
		return contains(turn.User)
	})
}
