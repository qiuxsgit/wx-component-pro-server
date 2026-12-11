package oaedit

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestComposeUsesSeparateOutputContract(t *testing.T) {
	for _, operation := range []string{"compose", "write"} {
		t.Run(operation, func(t *testing.T) {
			writer := NewAgent(modelFunc(func(_ context.Context, system, _ string, emit func(string) error) error {
				oldContract := strings.Contains(system, outputContracts["write"])
				if oldContract != (operation == "write") {
					t.Fatalf("ordinary write contract present=%v in %s", oldContract, operation)
				}
				if operation == "compose" {
					if !strings.Contains(system, "image_hint") || !strings.Contains(system, "读者") {
						t.Fatal("compose prompt did not include metadata and reader guidance")
					}
					return emit("{\"title\":\"第一笔怎么记\",\"digest\":\"打开记账页\",\"image_hint\":\"现有记账页截图\"}\n正文")
				}
				return emit("正文")
			}))
			formatter := NewAgent(modelFunc(func(_ context.Context, _, _ string, emit func(string) error) error {
				return emit("[]")
			}))
			req := Request{Operation: operation, Instruction: "介绍一句话记账"}
			if err := NewComposeAgent(writer, formatter).Run(t.Context(), req, func(Event) error { return nil }); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPromptOrderOnWire(t *testing.T) {
	type message struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	sent := make(chan []message, 5)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []message `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		sent <- req.Messages
		answer := "下一段"
		if strings.Contains(req.Messages[1].Content, `"operation":"format"`) ||
			strings.Contains(req.Messages[1].Content, `"operation":"review"`) {
			answer = "[]"
		}
		_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"`+answer+`"}}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	a := NewAgent(NewClient(server.URL, "key", "model", server.Client()))
	req := Request{Operation: "continue", Title: "咖啡", Direction: "清楚", Instruction: "写细节", Blocks: []Block{{1, "paragraph", "原有正文"}}}
	run := func() {
		t.Helper()
		if err := a.Run(t.Context(), req, func(Event) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	run()
	req.Instruction = "写收尾"
	run()
	req.Operation = "format"
	run()
	req.Operation = "review"
	run()
	req.Operation = "write"
	run()
	first, second := <-sent, <-sent
	if first[0].Role != "system" || first[1].Role != "user" || first[0] != second[0] {
		t.Fatal("changing the request changed its system message")
	}
	common, skill, ok := strings.Cut(first[0].Content, "\n\n## 输出约定\n")
	if !ok || !strings.Contains(skill, "## 技能\n") {
		t.Fatal("operation-specific prompts must follow the common prefix")
	}
	for _, operation := range []string{"format", "review", "write"} {
		messages := <-sent
		if !strings.HasPrefix(messages[0].Content, common+"\n\n## 输出约定\n") {
			t.Fatalf("%s did not use the common prompt prefix", operation)
		}
	}
	if strings.Index(first[1].Content, "原有正文") > strings.Index(first[1].Content, "写细节") ||
		!strings.HasPrefix(second[1].Content, strings.Split(first[1].Content, "写细节")[0]) {
		t.Fatal("article content must precede the changing instruction")
	}
}
