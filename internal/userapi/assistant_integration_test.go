//go:build integration

package userapi

import (
	"context"
	"encoding/json"
	"errors"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
	"strings"
	"testing"
)

func TestAssistantReferenceBoundary(t *testing.T) {
	db := testdb.Open(t)
	ctx := t.Context()
	exec := func(q string) { testdb.Exec(t, db, q) }
	exec("INSERT INTO tenant(id,name,owner_account_id,created_at,updated_at) VALUES(977954,'assistant',977951,NOW(),NOW())")
	t.Cleanup(func() {
		for _, table := range []string{"project_node", "project_member"} {
			exec("DELETE FROM " + table + " WHERE project_id IN (SELECT id FROM workspace_project WHERE tenant_id=977954)")
		}
		for _, table := range []string{"workspace_project", "tenant_member"} {
			exec("DELETE FROM " + table + " WHERE tenant_id=977954")
		}
		exec("DELETE FROM tenant WHERE id=977954")
		exec("DELETE FROM account WHERE id=977951")
	})
	exec("INSERT INTO account(id,phone,created_at,updated_at) VALUES(977951,'19900977951',NOW(),NOW())")
	exec("INSERT INTO tenant_member VALUES(977951,977954,977951,1,NOW(),NOW())")
	actor := project.Actor{TenantID: 977954, UserID: 977951}
	s := &project.Store{DB: db, IDs: testdb.IDGen(t, db, "workspace_project", "project_member", "project_node")}
	p := project.Project{Name: "项目"}
	if e := s.Save(ctx, actor, &p); e != nil {
		t.Fatal(e)
	}
	save := func(n *project.Node) {
		t.Helper()
		if e := s.SaveNode(ctx, actor, p.ID, n); e != nil {
			t.Fatal(e)
		}
	}
	dir := project.Node{Name: "文档", Kind: "dir"}
	save(&dir)
	text := "产品介绍"
	allowed := project.Node{Kind: "text", Name: "项目.md", Text: &text, ParentID: dir.ID}
	save(&allowed)
	hidden := project.Node{Kind: "text", Name: "保密.md", Text: &text}
	save(&hidden)
	ref := oaedit.Reference{ProjectID: p.ID, NodeID: dir.ID}
	session := assistantSession{store: s, actor: actor, logs: &memoryLog{}}
	req := oaedit.Request{Operation: "chat", Assistant: &oaedit.AssistantInput{Refs: []oaedit.Reference{ref}}, Instruction: "写一篇介绍"}
	if err := session.references(ctx, &req); err != nil {
		t.Fatal(err)
	}
	session.original = req
	req.Tools = &session
	list, _, err := session.Browse(ctx, oaedit.ToolCall{Name: "search_files", Query: "产品", Reference: ref})
	if err != nil || len(list.Items) != 1 || list.Items[0].Name != allowed.Name {
		t.Fatal(list, err)
	}
	call := oaedit.ToolCall{Name: "read_file", Reference: oaedit.Reference{ProjectID: p.ID, NodeID: hidden.ID}}
	if _, _, err := session.Browse(ctx, call); !errors.Is(err, errReference) {
		t.Fatal("leaked sibling")
	}
	call.NodeID = allowed.ID
	model := aiTestModel(func(_ context.Context, system, body string, emit func(string) error) error {
		if strings.Contains(system, text) || strings.Contains(body, "保密") {
			t.Fatal("wrong model channel")
		}
		if !strings.Contains(body, text) {
			return emit(string(mustToolJSON(t, call)))
		}
		return emit(`{"type":"reply","text":"已查阅"}`)
	})
	prompts, _ := testAIPrompts(ctx)
	prompts.Fragments["assistant_questions"] = "question"
	prompts.Fragments["assistant_files"] = "tools"
	var progress []string
	if err = oaedit.NewAgentWithPrompts(model, prompts).Run(ctx, req, func(e oaedit.Event) error {
		if e.Text != "" {
			progress = append(progress, e.Text)
		}
		return nil
	}); err != nil || len(progress) != 2 || progress[1] != "已查阅" {
		t.Fatal(progress, err)
	}
	results := []oaedit.ToolResult{list}
	if err = session.Recheck(ctx, results); err != nil {
		t.Fatal(err)
	}
	allowed.ParentID = 0
	save(&allowed)
	if session.Recheck(ctx, results) == nil {
		t.Fatal("stale results passed recheck")
	}
	if _, _, err := session.Browse(ctx, call); !errors.Is(err, errReference) {
		t.Fatal("moved file still accessible")
	}
}
func mustToolJSON(t *testing.T, c oaedit.ToolCall) []byte {
	t.Helper()
	b, e := json.Marshal(struct {
		Type string `json:"type"`
		oaedit.ToolCall
	}{"tool", c})
	if e != nil {
		t.Fatal(e)
	}
	return b
}
