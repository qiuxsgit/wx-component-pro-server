package userapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAssistantResume(t *testing.T) {
	ctx := t.Context()
	c := cache.NewLocal()
	req := oaedit.Request{Operation: "chat", Instruction: "介绍", Assistant: &oaedit.AssistantInput{Conversation: "a", Article: "1", Revision: "1"}}
	qs := []oaedit.Question{{ID: "1", Kind: "single", Text: "方向", Options: []oaedit.Option{{ID: "A", Label: "教程"}}}}
	pending := assistantSession{cache: c, scope: "1:1:app", prompts: oaedit.PromptSnapshot{Persona: "原配置"}}
	id, e := pending.pause(ctx, req, qs)
	if e != nil {
		t.Fatal(e)
	}
	req.Assistant.TaskID = id
	req.Assistant.Answers = []oaedit.Answer{{ID: "1", Selected: []string{"A"}}}
	other := assistantSession{cache: c, scope: "1:2:app"}
	if other.resume(ctx, &req) == nil {
		t.Fatal("wrong user accepted")
	}
	req.Assistant.Revision = "2"
	if pending.resume(ctx, &req) == nil {
		t.Fatal("wrong revision accepted")
	}
	req.Assistant.Revision = "1"
	fresh := assistantSession{cache: c, scope: pending.scope}
	if e = fresh.resume(ctx, &req); e != nil || fresh.prompts.Persona != "原配置" {
		t.Fatal(e)
	}
	if pending.resume(ctx, &req) == nil {
		t.Fatal("duplicate accepted")
	}
}
func TestAssistantAccess(t *testing.T) {
	qs := []oaedit.Question{{ID: "1", Kind: "access", Text: "需要截图"}}
	if validAnswers(qs, []oaedit.Answer{{ID: "1", Text: "允许"}}) {
		t.Fatal("text must not grant")
	}
	if !validAnswers(qs, []oaedit.Answer{{ID: "1", Selected: []string{"deny"}}}) {
		t.Fatal("deny")
	}
}

func TestAssistantHTTP(t *testing.T) {
	count := 0
	model := aiTestModel(func(_ context.Context, system, body string, emit func(string) error) error {
		count++
		if !strings.Contains(system, "测试规则1") {
			t.Error("changed snapshot")
		}
		if count == 1 {
			return emit(`{"type":"ask_user","questions":[{"kind":"single","id":"q","text":"方向？","options":[{"id":"a","label":"教程"}]}]}`)
		}
		if !strings.Contains(body, "教程") || !strings.Contains(body, `"selected":["a"]`) {
			t.Errorf("missing answer %s", body)
		}
		return emit(`{"type":"reply","text":"收到"}`)
	})
	r, c, _, _, _ := newAIFixture(t, model, func(ctx context.Context) (oaedit.PromptSnapshot, error) {
		p, _ := testAIPrompts(ctx)
		p.Fragments["assistant_questions"] = fmt.Sprintf("测试规则%d", count+1)
		p.Fragments["assistant_files"] = "资料"
		return p, nil
	})
	req := oaedit.Request{Operation: "chat", Instruction: "给个建议", Assistant: &oaedit.AssistantInput{Conversation: "conv", Article: "art", Revision: "rev"}}
	send := func() string {
		raw, _ := json.Marshal(req)
		h := aiRequest(t.Context(), "", c)
		h.Body = io.NopCloser(bytes.NewReader(raw))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, h)
		return w.Body.String()
	}
	first := send()
	for _, line := range strings.Split(first, "\n") {
		var e oaedit.Event
		if json.Unmarshal([]byte(line), &e) == nil && e.Type == "questions" {
			req.Assistant.TaskID = e.TaskID
		}
	}
	if req.Assistant.TaskID == "" {
		t.Fatal(first)
	}
	req.Assistant.Answers = []oaedit.Answer{{ID: "q", Selected: []string{"a"}}}
	if s := send(); !strings.Contains(s, "收到") {
		t.Fatal(s)
	}
	if s := send(); count != 2 || !strings.Contains(s, "问题已失效") {
		t.Fatal(s)
	}
}
func TestAssistantScope(t *testing.T) {
	nodes := []project.Node{{ID: 1, Kind: "dir"}, {ID: 2, ParentID: 1}, {ID: 3}}
	refs := []oaedit.Reference{{ProjectID: 1, NodeID: 1}, {ProjectID: 2, NodeID: 3}}
	if !permitted(refs, nodes, 1, 2) || permitted(refs, nodes, 1, 3) || permitted(refs, nodes, 2, 2) {
		t.Fatal("mixed reference scopes")
	}
}

func TestAssistantExplicitRoot(t *testing.T) {
	for _, raw := range []string{`{"project_id":"3"}`, `{"project_id":"3","node_id":null}`} {
		var in oaedit.AssistantInput
		if json.Unmarshal([]byte(`{"refs":[`+raw+`]}`), &in) == nil {
			t.Errorf("invalid scope accepted: %s", raw)
		}
	}
	var in oaedit.AssistantInput
	if err := json.Unmarshal([]byte(`{"refs":[{"project_id":"3","node_id":"0"}]}`), &in); err != nil {
		t.Fatal(err)
	}
}
func TestAssistantCancelDuringPrepare(t *testing.T) {
	ctx := t.Context()
	c := cache.NewLocal()
	req := oaedit.Request{Operation: "chat", Instruction: "介绍", Assistant: &oaedit.AssistantInput{Conversation: "a", Article: "1", Revision: "1"}}
	qs := []oaedit.Question{{ID: "q", Kind: "text", Text: "方向"}}
	session := assistantSession{cache: c, scope: "1:1:app"}
	id, err := session.pause(ctx, req, qs)
	if err != nil {
		t.Fatal(err)
	}
	req.Assistant.TaskID = id
	req.Assistant.Answers = []oaedit.Answer{{ID: "q", Text: "介绍"}}
	if err = session.resume(ctx, &req); err != nil {
		t.Fatal(err)
	}
	if err = session.finishResume(ctx, false); err != nil {
		t.Fatal(err)
	}
	if err = session.resume(ctx, &req); err != nil {
		t.Fatal(err)
	}
	if err = c.Del(ctx, session.key(id)); err != nil {
		t.Fatal(err)
	}
	if err = session.finishResume(ctx, false); err != nil {
		t.Fatal(err)
	}
	if err = session.resume(ctx, &req); err == nil {
		t.Fatal("cancelled question restored")
	}
}
