package oaedit

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/jpeg"
	"strings"
	"testing"
)

type assistantFixture struct{ calls []string }

func (f *assistantFixture) Recheck(context.Context, []ToolResult) error { return nil }
func (f *assistantFixture) Browse(_ context.Context, c ToolCall) (ToolResult, string, error) {
	f.calls = append(f.calls, c.Name)
	if c.Name == "list_files" {
		return ToolResult{ToolCall: c, NameLabel: "浏览项目目录", Items: []Material{{Reference: Reference{c.ProjectID, 1}, Name: "宣传资料.md", Kind: "text"}}}, "", nil
	}
	if c.Name == "read_file" {
		return ToolResult{ToolCall: c, NameLabel: "宣传资料.md", Text: "对话记账"}, "", nil
	}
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

func TestAssistantEditingAfterReadingProject(t *testing.T) {
	const rewrite = `{"type":"action","skill":"rewrite","instruction":"介绍对话记账"}`

	for _, tc := range []struct {
		name, output, wantError string
	}{
		{"text only", rewrite, ""},
		{"rewrite does not insert images", `{"type":"action","skill":"rewrite","instruction":"介绍对话记账","images":[{"project_id":"3","node_id":"7","version":2,"after_paragraph":1}]}`, ""},
		{"unused image metadata", `{"type":"action","skill":"rewrite","instruction":"介绍对话记账","images":[{"project_id":3,"node_id":7}]}`, ""},
		{"JSON code block", "```json\n" + rewrite + "\n```", ""},
		{"nonempty draft", `{"type":"action","skill":"compose","instruction":"重做宣传稿"}`, "compose_requires_empty"},
		{"unknown skill", `{"type":"action","skill":"publish","instruction":"发布"}`, "invalid_output"},
		{"multiple results", rewrite + rewrite, "invalid_output"},
		{"trailing commentary", "```json\n" + rewrite + "\n```说明", "invalid_output"},
		{"invalid image metadata", `{"type":"action","skill":"write","instruction":"写宣传稿","images":[{"project_id":3,"node_id":7}]}`, "invalid_output"},
		{"unapproved image", `{"type":"action","skill":"write","instruction":"写宣传稿","images":[{"project_id":"3","node_id":"99","version":1,"after_paragraph":1}]}`, "material_access"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cursor := 0
			req := Request{
				Operation: "chat", Instruction: "重新做一下这个宣传吧、读取项目资料", Platform: true,
				Blocks: []Block{{0, "paragraph", "原宣传文案"}}, Cursor: &cursor, Skills: []string{"write", "rewrite"},
				Assistant: &AssistantInput{Refs: []Reference{{3, 0}}}, Tools: new(assistantFixture),
			}
			outputs := []string{
				`{"type":"tool","name":"list_files","project_id":"3"}`,
				`{"type":"tool","name":"read_file","project_id":"3","node_id":"1"}`,
				tc.output,
			}
			model := modelFunc(func(_ context.Context, _, input string, emit func(string) error) error {
				if len(outputs) == 1 && !strings.Contains(input, "对话记账") {
					t.Fatal("missing project text")
				}
				out := outputs[0]
				outputs = outputs[1:]
				return emit(out)
			})
			var action Event
			reads := 0
			err := NewAgent(model).Run(t.Context(), req, func(e Event) error {
				switch e.Type {
				case "material":
					reads++
				case "action":
					action = e
				}
				return nil
			})
			if reads != 2 {
				t.Fatal(reads, err)
			}
			if tc.wantError != "" {
				var failure *StageError
				if !errors.As(err, &failure) || failure.Code != tc.wantError || action.Type != "" {
					t.Fatalf("got %v, %v", action, err)
				}
				return
			}
			if err != nil || action.Skill != "rewrite" || action.Instruction != "介绍对话记账" || len(action.Images) != 0 {
				t.Fatalf("got %v, %v", action, err)
			}
		})
	}
}

const dsmlRead = `<｜｜DSML｜｜ calls>
<｜｜DSML｜｜ invoke name="tool">
<｜｜DSML｜｜ parameter name="name" string="true">read_file</｜｜DSML｜｜ parameter>
<｜｜DSML｜｜ parameter name="project_id" string="true">1</｜｜DSML｜｜ parameter>
<｜｜DSML｜｜ parameter name="node_id" string="true">1</｜｜DSML｜｜ parameter>
</｜｜DSML｜｜ invoke>
</｜｜DSML｜｜ calls>`

func TestAssistantDeepSeekProjectAfterClearingBody(t *testing.T) {
	const list = `{"type":"tool","name":"list_files","project_id":"1"}`
	const action = `{"type":"action","skill":"compose","instruction":"依据对话记账重新编写"}`
	outputs := []string{list + "\n\n本轮只需输出目录请求。✅" + list, dsmlRead, action}
	model := modelFunc(func(_ context.Context, _, input string, emit func(string) error) error {
		if len(outputs) == 1 && (!strings.Contains(input, `"project_id":"1","node_id":"1","name":"read_file"`) || !strings.Contains(input, "对话记账")) {
			t.Fatal("missing project text")
		}
		out := outputs[0]
		outputs = outputs[1:]
		return emit(out)
	})
	cursor := 0
	tools := new(assistantFixture)
	req := Request{Operation: "chat", Platform: true, Instruction: "我都删除了 你重新编写吧",
		History: []ChatTurn{{User: "读完资料后重写宣传稿", Reply: "请先选择文字"}},
		Blocks:  []Block{{0, "paragraph", ""}}, Cursor: &cursor, Skills: []string{"compose", "write"},
		Assistant: &AssistantInput{Refs: []Reference{{1, 0}}, Vision: true}, Tools: tools}
	var result Event
	err := NewAgent(model).Run(t.Context(), req, func(e Event) error { result = e; return nil })
	if err != nil || result.Skill != "compose" || strings.Join(tools.calls, ",") != "list_files,read_file" {
		t.Fatalf("skill=%s, tools=%v, err=%v", result.Skill, tools.calls, err)
	}
}

func TestAssistantRejectsAmbiguousProjectCalls(t *testing.T) {
	const list = `{"type":"tool","name":"list_files","project_id":"1"}`
	const action = `{"type":"action","skill":"compose","instruction":"成稿"}`
	for _, out := range []string{
		list + "改用另一个项目" + strings.Replace(list, "1", "2", 1),
		list + action + list, list + dsmlRead + list, action + "重复" + action, dsmlRead + dsmlRead,
		strings.Replace(dsmlRead, "read_file", "update_file", 1),
		strings.Replace(dsmlRead, "node_id", "project_id", 1),
	} {
		tools := new(assistantFixture)
		req := Request{Operation: "chat", Instruction: "写稿", Skills: []string{"compose"}, Assistant: &AssistantInput{}, Tools: tools}
		model := modelFunc(func(_ context.Context, _, _ string, emit func(string) error) error { return emit(out) })
		err := NewAgent(model).Run(t.Context(), req, func(e Event) error {
			if e.Type != "stage" {
				t.Fatalf("unexpected %s", e.Type)
			}
			return nil
		})
		if err == nil || len(tools.calls) != 0 {
			t.Fatalf("accepted %q", out)
		}
	}
}
