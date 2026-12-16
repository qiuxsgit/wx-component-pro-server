package oaedit

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGuidedCompose(t *testing.T) {
	for _, out := range []string{
		`{"question":"可以举一个输入和结果的例子吗？"}`,
		"{\"question\":\"可以举一个输入和结果的例子吗？\"}\n不应变成正文",
		"{\"title\":\"记一笔\",\"digest\":\"怎么记账\",\"image_positions\":[2,1]}\n午饭26\n\n记账卡片",
	} {
		writer := NewAgent(modelFunc(func(_ context.Context, system, _ string, emit func(string) error) error {
			if !strings.Contains(system, "question") || !strings.Contains(system, "image_positions") {
				t.Fatal(system)
			}
			if err := emit(out[:5]); err != nil {
				return err
			}
			return emit(out[5:])
		}))
		formatted := false
		formatter := NewAgent(modelFunc(func(_ context.Context, _, _ string, emit func(string) error) error {
			formatted = true
			return emit("[]")
		}))
		var question, body string
		var positions []int
		err := NewComposeAgent(writer, formatter).Run(t.Context(), Request{Operation: "compose", Guided: "ask", Instruction: "介绍下单前"}, func(e Event) error {
			switch e.Type {
			case "question":
				question = e.Text
			case "delta":
				body += e.Text
			case "compose":
				positions = e.ImagePositions
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out, "question") {
			if question != "可以举一个输入和结果的例子吗？" || body != "" || formatted {
				t.Fatalf("%q %q %v", question, body, formatted)
			}
		} else if !formatted || body != "午饭26\n\n记账卡片" || len(positions) != 2 || positions[0] != 2 {
			t.Fatalf("%q %v", body, positions)
		}
	}
}

func TestGuidedVision(t *testing.T) {
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, image.NewRGBA(image.Rect(0, 0, 2, 2)), nil); err != nil {
		t.Fatal(err)
	}
	preview := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(jpg.Bytes())
	request := Request{Operation: "compose", Guided: "write", Instruction: "聊天记账", ImagePreviews: []string{preview}}
	for _, bad := range []string{"https://example.org", "data:image/jpeg;base64,AAAA"} {
		invalid := request
		invalid.ImagePreviews = []string{bad}
		if Validate(invalid) == nil {
			t.Fatal("invalid image accepted")
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if !bytes.Contains(b, []byte(`"type":"image_url"`)) || !bytes.Contains(b, []byte(preview)) || bytes.Contains(b, []byte("image_previews")) {
			t.Error("wrong multimodal payload")
		}
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"{\\\"title\\\":\\\"记一笔\\\"}\\n正文\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	formatter := NewAgent(modelFunc(func(_ context.Context, _, user string, emit func(string) error) error {
		if strings.Contains(user, "base64") {
			t.Error("images sent to formatter")
		}
		return emit("[]")
	}))
	if err := NewComposeAgent(NewAgent(NewClient(srv.URL, "", "test", nil)), formatter).Run(t.Context(), request, func(Event) error { return nil }); err != nil {
		t.Fatal(err)
	}
}

func TestWritingWithPastedImages(t *testing.T) {
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, image.NewRGBA(image.Rect(0, 0, 2, 2)), nil); err != nil {
		t.Fatal(err)
	}
	preview := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(jpg.Bytes())
	req := Request{Operation: "write", Instruction: "参考图片写一句介绍", Title: "游记", ImagePreviews: []string{preview}}
	for _, operation := range []string{"write", "continue"} {
		req.Operation = operation
		agent := NewAgent(modelFunc(func(ctx context.Context, system, user string, emit func(string) error) error {
			if strings.Contains(user, "base64") || len(ctx.Value(previewKey{}).([]string)) != 1 {
				t.Fatal("preview must only appear in multimodal content")
			}
			return emit("山中小路")
		}))
		if err := agent.RunText(t.Context(), req, func(Event) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	req.Operation = "chat"
	req.Instruction = "去掉截图中的操作提示"
	req.CanDeleteText = true
	agent := NewAgent(modelFunc(func(ctx context.Context, system, user string, emit func(string) error) error {
		if strings.Contains(user, "base64") || ctx.Value(previewKey{}) == nil || !strings.Contains(system, "截图") {
			t.Error("missing screenshot context")
		}
		return emit(`{"type":"clarify","text":"请选中要删除的文字。"}`)
	}))
	if err := agent.Run(t.Context(), req, func(Event) error { return nil }); err != nil {
		t.Error(err)
	}
	req.CanDeleteText = false
	for _, operation := range []string{"chat", "format", "review", "draft", "compose"} {
		req.Operation = operation
		if Validate(req) == nil {
			t.Errorf("%s accepted unsupported previews", operation)
		}
	}
	req.Operation = "write"
	req.Guided = "ask"
	if Validate(req) == nil {
		t.Fatal("guided writing must stay limited to compose")
	}
	req.Guided = ""
	for _, invalid := range [][]string{{"https://example.org"}, {preview, preview, preview, preview, preview}} {
		req.ImagePreviews = invalid
		if Validate(req) == nil {
			t.Fatal("invalid previews accepted")
		}
	}
}
