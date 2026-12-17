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

func TestComposeLayoutUsesInstructionsAndRichStyles(t *testing.T) {
	writer := NewAgent(modelFunc(func(_ context.Context, _, _ string, emit func(string) error) error {
		return emit("假期来读书。\n\n本周五截止报名。")
	}))
	formatter := NewAgent(modelFunc(func(_ context.Context, system, input string, emit func(string) error) error {
		for _, key := range []string{"lead", "border", "background", "font_family", "highlights", "underline"} {
			if !strings.Contains(system, key) {
				t.Errorf("missing layout guidance for %s", key)
			}
		}
		if !strings.Contains(input, "引言用衬线字体") || !strings.Contains(input, `"platform":true`) {
			t.Errorf("missing layout context: %s", input)
		}
		return emit(`[{"block":0,"style":"lead","font_family":"serif","font_size":18,"border":"left","border_color":"#167765","background":"#effaf7","align":"left"},
			{"block":1,"highlights":[{"quote":"本周五","underline":true,"color":"#AB3020","bold":true}]}]`)
	}))
	var count int
	err := NewComposeAgent(writer, formatter).Run(t.Context(), Request{Operation: "compose", Platform: true, Instruction: "写活动通知，引言用衬线字体"}, func(event Event) error {
		if event.Type == "layout" {
			count = len(*event.Changes)
		}
		return nil
	})
	if err != nil || count != 2 {
		t.Fatalf("layout count=%d err=%v", count, err)
	}
}

func TestLayoutStyleValidation(t *testing.T) {
	for _, tc := range []struct {
		fields string
		valid  bool
	}{
		{`"underline":true`, true},
		{`"border":"box","background":"#FFFAEE"`, true},
		{`"highlights":[{"quote":"第二场","italic":true}]`, true},
		{`"style":"heading","level":2,"color":"red;position:fixed"`, false},
		{`"background":"url(x)"`, false},
		{`"font_family":"custom"`, false},
		{`"font_size":90`, false},
		{`"border":"double"`, false},
		{`"highlights":[{"quote":"第三场","bold":true}]`, false},
		{`"highlights":[{"quote":"场","underline":true}]`, false},
		{`"highlights":[{"quote":"第二场","bold":true},{"quote":"第二","italic":true}]`, false},
	} {
		t.Run(tc.fields, func(t *testing.T) {
			a := NewAgent(modelFunc(func(_ context.Context, _, _ string, emit func(string) error) error {
				return emit(`[{"block":4,` + tc.fields + `}]`)
			}))
			err := a.Run(t.Context(), Request{Operation: "format", Platform: true, Blocks: []Block{{4, "paragraph", "第一场和第二场"}}}, func(Event) error { return nil })
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v err=%v", tc.valid, err)
			}
		})
	}
}

func TestLegacyLayoutOnlyAdvertisesSupportedStyles(t *testing.T) {
	a := NewAgent(modelFunc(func(_ context.Context, system, _ string, emit func(string) error) error {
		if strings.Contains(system, "border_color") || !strings.Contains(system, "underline") {
			t.Error("legacy layout should only offer supported styles")
		}
		return emit(`[{"block":0,"highlights":[{"quote":"周五","underline":true}]}]`)
	}))
	if err := a.Run(t.Context(), Request{Operation: "format", Blocks: []Block{{0, "paragraph", "周五截止"}}}, func(Event) error { return nil }); err != nil {
		t.Fatal(err)
	}
}

func TestPlatformPresetFormat(t *testing.T) {
	for _, change := range []Change{{Style: "callout"}, {Border: "top"}, {Style: "lead", Accent: "#247568"}} {
		if !validChange(change, "提示", true) || validChange(change, "提示", false) {
			t.Fatalf("wrong platform scope: %+v", change)
		}
	}
	if validChange(Change{Style: "lead", Accent: "red"}, "提示", true) || !strings.Contains(defaultPrompts().Fragments["output_format"], "callout") {
		t.Fatal("invalid preset contract")
	}
}
