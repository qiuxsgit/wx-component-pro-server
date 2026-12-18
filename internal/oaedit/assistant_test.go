package oaedit

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/jpeg"
	"strings"
	"testing"
)

type assistantFixture struct{ calls []string }

func (f *assistantFixture) Recheck(context.Context, []ToolResult) error { return nil }
func (f *assistantFixture) Browse(_ context.Context, c ToolCall) (ToolResult, string, error) {
	f.calls = append(f.calls, c.Name)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2)), nil); err != nil {
		return ToolResult{}, "", err
	}
	return ToolResult{ToolCall: c, NameLabel: "文件.png", Items: []Material{{Name: "文件.png"}}}, "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}
func (f *assistantFixture) Pause(context.Context, []Question) (string, error) { return "pending", nil }
func (f *assistantFixture) CheckImages(_ context.Context, list []Attachment) error {
	if len(list) != 1 || list[0].NodeID != 7 {
		return &StageError{"chat", "material_access"}
	}
	f.calls = append(f.calls, "check")
	return nil
}
func TestAssistantReadsImageAndChecksSelection(t *testing.T) {
	f := new(assistantFixture)
	model := modelFunc(func(ctx context.Context, system, input string, emit func(string) error) error {
		if len(f.calls) == 0 {
			return emit(`{"type":"tool","name":"view_image","project_id":"3","node_id":"7"}`)
		}
		if len(f.calls) == 2 {
			if ctx.Value(previewKey{}) != nil || strings.Contains(input, "文件.png") || strings.Contains(input, "旧档案") {
				t.Fatal("previous project data reused")
			}
			return emit(`{"type":"reply","text":"收到"}`)
		}
		if !strings.Contains(input, "文件.png") || ctx.Value(previewKey{}) == nil || strings.Contains(input, "data:image") {
			t.Fatal("preview outside image channel")
		}
		return emit(`{"type":"action","instruction":"真实配图","skill":"compose","images":[{"project_id":"3","node_id":"7","version":2,"after_paragraph":2}]}`)
	})
	req := Request{Operation: "chat", Tools: f, Assistant: &AssistantInput{Vision: true}, Skills: []string{"compose"}, Instruction: "写稿"}
	req.Materials = []ToolResult{{Items: []Material{{Profile: map[string]string{"positioning": "旧档案"}}}}}
	var result Event
	agent := NewAgent(model)
	if err := agent.Run(t.Context(), req, func(e Event) error { result = e; return nil }); err != nil {
		t.Fatal(err)
	}
	if len(result.Images) != 1 || len(f.calls) != 2 || f.calls[1] != "check" {
		t.Fatal(result, f.calls)
	}
	req.Materials = nil
	if err := agent.Run(t.Context(), req, func(Event) error { return nil }); err != nil {
		t.Fatal(err)
	}
}
func TestQuestionsCannotSetAccess(t *testing.T) {
	if validQuestions([]Question{{ID: "bad", Kind: "access", Text: "?"}}) {
		t.Fatal("model supplied permissions")
	}
	if !validQuestions([]Question{{ID: "a", Kind: "text", Text: "?"}, {ID: "b", Kind: "multiple", Text: "?", Options: []Option{{ID: "answer", Label: "!"}}}}) {
		t.Fatal("invalid questions")
	}
}

func TestAssistantFallsBackToText(t *testing.T) {
	for _, vision := range []bool{true, false} {
		f := new(assistantFixture)
		rounds := 0
		model := modelFunc(func(ctx context.Context, _, _ string, emit func(string) error) error {
			rounds++
			if rounds == 1 {
				return emit(`{"type":"tool","name":"view_image","project_id":"3","node_id":"7"}`)
			}
			if ctx.Value(previewKey{}) != nil {
				return &StageError{"chat", "image_rejected"}
			}
			return emit(`{"type":"reply","text":"文字结果"}`)
		})
		req := Request{Operation: "chat", Tools: f, Assistant: &AssistantInput{Vision: vision}, Instruction: "写稿"}
		var status bool
		var answer string
		err := NewAgent(model).Run(t.Context(), req, func(e Event) error {
			if e.Type == "material" && strings.Contains(e.Text, "识图") {
				status = true
			}
			if e.Type == "reply" {
				answer = e.Text
			}
			return nil
		})
		if err != nil || !status || answer != "文字结果" || !vision && len(f.calls) != 0 {
			t.Fatalf("fallback %v %v %q %v", vision, err, answer, f.calls)
		}
	}
}

func TestAssistantDisabledVisionAlsoChecksBudget(t *testing.T) {
	f := new(assistantFixture)
	calls := 0
	model := modelFunc(func(_ context.Context, _, _ string, emit func(string) error) error {
		calls++
		return emit(`{"type":"tool","name":"view_image","project_id":"3","node_id":"7"}`)
	})
	req := Request{Operation: "chat", Tools: f, Assistant: &AssistantInput{}}
	req.Instruction = strings.Repeat("字", maxInput-assistantSize(req))
	if err := NewAgent(model).Run(t.Context(), req, func(Event) error { return nil }); err == nil || calls != 1 {
		t.Fatal(calls, err)
	}
}

func TestAssistantProfileBudget(t *testing.T) {
	profile := map[string]string{"positioning": ""}
	req := Request{Operation: "chat", Assistant: &AssistantInput{}, Materials: []ToolResult{{Items: []Material{{Profile: profile}}}}}
	req.Instruction = strings.Repeat("字", maxInput-assistantSize(req)-4000)
	profile["positioning"] = strings.Repeat("🍊", 4000)
	if err := Validate(req); err != nil {
		t.Fatal(err)
	}
	req.Instruction += "字"
	if err := Validate(req); err == nil || !strings.Contains(err.Error(), "档案") {
		t.Fatal("over budget", err)
	}
}

func TestAssistantRejectsProfileWrites(t *testing.T) {
	tools := new(assistantFixture)
	req := Request{Operation: "chat", Assistant: &AssistantInput{}, Tools: tools, Instruction: "写稿"}
	model := modelFunc(func(_ context.Context, system, _ string, emit func(string) error) error {
		if strings.Contains(system, "update_project_profile") {
			t.Fatal("MCP write tool exposed")
		}
		return emit(`{"type":"tool","name":"update_project_profile","project_id":"3","version":2,"precautions":"test"}`)
	})
	if err := NewAgent(model).Run(t.Context(), req, func(Event) error { return nil }); err == nil || len(tools.calls) != 0 {
		t.Fatal("profile write accepted", err)
	}
}
