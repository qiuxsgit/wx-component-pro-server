package oaedit

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

type modelFunc func(context.Context, string, string, func(string) error) error

func (f modelFunc) Stream(ctx context.Context, system, user string, emit func(ModelDelta) error) error {
	return f(ctx, system, user, func(text string) error { return emit(ModelDelta{Content: text}) })
}

func TestAgentOperations(t *testing.T) {
	for _, tc := range []struct {
		name, operation     string
		answers, paragraphs []string
		stages              []string
		failedStage         string
	}{
		{"continue", "continue", []string{"接着写\n\n仍是一段"}, []string{"接着写 仍是一段"}, []string{"continue"}, ""},
		{"draft", "draft", []string{"第一段\n\n第二段", `[]`, `[]`}, []string{"第一段", "第二段"}, []string{"write", "format", "review"}, ""},
		{"stop after invalid layout", "draft", []string{"已经写好", `[{"block":99,"style":"heading","level":2}]`}, []string{"已经写好"}, []string{"write", "format"}, "format"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			model := modelFunc(func(_ context.Context, _, user string, emit func(string) error) error {
				if calls >= len(tc.answers) {
					t.Fatal("unexpected model call")
				}
				if calls == 0 && !strings.Contains(user, "写给新手") {
					t.Error("missing free-form direction")
				}
				out := tc.answers[calls]
				calls++
				return emit(out)
			})
			var stages, paragraphs []string
			err := NewAgent(model).Run(t.Context(), Request{Operation: tc.operation, Title: "手冲咖啡", Instruction: "讲怎么选口味", Direction: "写给新手"}, func(event Event) error {
				if event.Type == "stage" {
					stages = append(stages, event.Stage)
				}
				if event.Type == "paragraph" {
					paragraphs = append(paragraphs, event.Text)
				}
				return nil
			})
			var failed *StageError
			if tc.failedStage == "" && err != nil || tc.failedStage != "" && (!errors.As(err, &failed) || failed.Stage != tc.failedStage) {
				t.Fatalf("unexpected error %v", err)
			}
			if !slices.Equal(stages, tc.stages) || !slices.Equal(paragraphs, tc.paragraphs) {
				t.Fatalf("got stages %v paragraphs %v", stages, paragraphs)
			}
		})
	}
}

func TestLayoutRequiresExplicitBlockID(t *testing.T) {
	for _, tc := range []struct {
		response string
		valid    bool
	}{
		{`[{"style":"heading","level":2}]`, false},
		{`[{"block":null,"style":"heading","level":2}]`, false},
		{`[{"block":0,"style":"heading","level":2}]`, true},
	} {
		t.Run(tc.response, func(t *testing.T) {
			agent := NewAgent(modelFunc(func(_ context.Context, _, _ string, emit func(string) error) error { return emit(tc.response) }))
			var layout bool
			err := agent.Run(t.Context(), Request{Operation: "format", Blocks: []Block{{ID: 0, Kind: "paragraph", Text: "第一段"}}}, func(event Event) error {
				layout = layout || event.Type == "layout"
				return nil
			})
			if (err == nil) != tc.valid || layout != tc.valid {
				t.Fatalf("valid=%v, emitted layout=%v, err=%v", tc.valid, layout, err)
			}
		})
	}
}
