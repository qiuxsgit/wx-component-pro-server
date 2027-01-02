package oaedit

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestComposeUsesSeparateOutputContract(t *testing.T) {
	for _, operation := range []string{"compose", "write"} {
		t.Run(operation, func(t *testing.T) {
			writer := NewAgent(modelFunc(func(_ context.Context, system, _ string, emit func(string) error) error {
				oldContract := strings.Contains(system, defaultPrompts().Fragments["output_write"])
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
	common, _, ok := strings.Cut(first[0].Content, defaultPrompts().Fragments["output_continue"])
	if !ok || !strings.Contains(first[0].Content, defaultPrompts().Skills["continue"]) {
		t.Fatal("missing operation contract or skill")
	}
	for _, operation := range []string{"format", "review", "write"} {
		messages := <-sent
		if !strings.HasPrefix(messages[0].Content, common) {
			t.Fatalf("%s did not use the common prompt prefix", operation)
		}
	}
	if strings.Index(first[1].Content, "原有正文") > strings.Index(first[1].Content, "写细节") ||
		!strings.HasPrefix(second[1].Content, strings.Split(first[1].Content, "写细节")[0]) {
		t.Fatal("article content must precede the changing instruction")
	}
}

func TestConfiguredPromptRequiredBeforeModelCall(t *testing.T) {
	req := Request{Operation: "chat", Instruction: "原话", Skills: []string{"write"}}
	prompts := defaultPrompts()
	delete(prompts.Skills, "chat")
	calls := 0
	model := modelFunc(func(_ context.Context, system, user string, emit func(string) error) error {
		calls++
		return emit(`{"type":"reply","text":"ok"}`)
	})
	err := NewAgentWithPrompts(model, prompts).Run(t.Context(), req, func(Event) error { return nil })
	if err == nil || calls != 0 {
		t.Fatalf("missing skill err=%v calls=%d", err, calls)
	}
}

func TestPromptSnapshotReload(t *testing.T) {
	snapshot := defaultPrompts()
	req := Request{Operation: "chat", Instruction: "原话", AttachmentCount: 1}
	received := []string{}
	model := modelFunc(func(_ context.Context, system, user string, emit func(string) error) error {
		received = append(received, system)
		if !strings.Contains(user, "原话") || strings.Contains(user, "指令") {
			t.Errorf("unexpected user data %s", user)
		}
		return emit(`{"type":"reply","text":"ok"}`)
	})
	first := NewAgentWithPrompts(model, snapshot)
	for _, key := range []string{"common", "output_chat", "chat_actions", "chat_attachment"} {
		snapshot.Fragments[key] = "新指令_" + key
	}
	if !strings.Contains(snapshot.systemPrompt("chat"), "新指令_chat_actions") {
		t.Fatal("工具配置未生效")
	}
	second := NewAgentWithPrompts(model, snapshot)
	for _, a := range []*Agent{first, second} {
		if err := a.Run(t.Context(), req, func(Event) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Contains(received[0], "新指令_") || strings.Count(received[1], "新指令_") != 4 {
		t.Fatalf("snapshot did not reload: %v", received)
	}
	delete(snapshot.Fragments, "chat_actions")
	err := NewAgentWithPrompts(model, snapshot).Run(t.Context(), req, func(Event) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "chat_actions") || len(received) != 2 {
		t.Fatalf("missing tool called model: %v", err)
	}
}

const agentSeedSQL = "sqls/release/v0.0.30.sql"

func pricingSeed() string {
	data, err := os.ReadFile("../../sqls/release/v0.0.90.sql")
	if os.IsNotExist(err) {
		data, err = os.ReadFile("../../sqls/develop/develop.sql")
	}
	if err != nil {
		panic(err)
	}
	_, body, _ := strings.Cut(string(data), "-- MCP pricing tools.")
	_, body, _ = strings.Cut(body, "\n")
	body, _, _ = strings.Cut(body, "WHERE p.id IS NULL;")
	return body + "WHERE p.id IS NULL;"
}

func managementSeed() string {
	const marker = "-- Workspace and platform MCP tools."
	files, err := filepath.Glob("../../sqls/release/v*.sql")
	if err != nil {
		panic(err)
	}
	var seeds []string
	for _, file := range append(files, "../../sqls/develop/develop.sql") {
		data, err := os.ReadFile(file)
		if err != nil {
			panic(err)
		}
		_, body, ok := strings.Cut(string(data), marker)
		if !ok {
			continue
		}
		_, body, _ = strings.Cut(body, "\n")
		body, _, _ = strings.Cut(body, "WHERE p.id IS NULL;")
		seeds = append(seeds, body+"WHERE p.id IS NULL;")
	}
	if len(seeds) == 0 {
		panic("MCP seed missing")
	}
	return strings.Join(seeds, "\n")
}

// The test fixture comes from the SQL seed. Runtime code never loads files.
func defaultPrompts() PromptSnapshot {
	data, err := os.ReadFile("../../" + agentSeedSQL)
	if err != nil {
		panic(err)
	}
	p := PromptSnapshot{Persona: "persona", Work: "work", Rules: []string{"rules"}, Skills: map[string]string{}, Fragments: map[string]string{}}
	for _, role := range agentRoles {
		p.Skills[role.operation] = "skill_" + role.operation
	}
	_, seed, _ := strings.Cut(string(data), "-- Shared Agent fragments.")
	seed, _, _ = strings.Cut(seed, "WHERE p.id IS NULL;")
	seed += "\n" + pricingSeed() + "\n" + managementSeed()
	for _, match := range regexp.MustCompile(`(?s)SELECT -\d+,'(?:common|output|scene|tool)','[^']+','([^']+)','((?:''|[^'])*)'`).FindAllStringSubmatch(seed, -1) {
		p.Fragments[match[1]] = strings.ReplaceAll(match[2], "''", "'")
	}
	return p
}

func TestPricingToolSeed(t *testing.T) {
	fragments := defaultPrompts().Fragments
	for _, tool := range []string{"list_model_billing", "upsert_model_billing", "list_model_prices", "upsert_model_price", "get_image_model", "set_image_model"} {
		if fragments["mcp_"+tool] == "" {
			t.Errorf("missing seed for %s", tool)
		}
	}
}

func NewAgent(model Model) *Agent { return NewAgentWithPrompts(model, defaultPrompts()) }

func TestManagementToolSeed(t *testing.T) {
	fragments := defaultPrompts().Fragments
	for _, name := range []string{"project_update_platform_article", "project_push_platform_draft", "mcp_get_platform_status", "mcp_list_mcp_call_logs", "mcp_get_image_access_detail", "mcp_decrypt_callback_event"} {
		if fragments[name] == "" {
			t.Errorf("missing %s", name)
		}
	}
}

func TestWorkspaceAnalyticsToolSeed(t *testing.T) {
	seed := managementSeed()
	for _, name := range []string{
		"get_mp_analytics", "get_mp_traffic_sources", "get_mp_retention", "get_mp_pages", "get_mp_portrait",
		"get_oa_analytics", "get_oa_read_sources", "get_ad_revenue", "get_ad_units", "get_ad_settlements",
		"get_analytics_sync_status",
	} {
		if strings.Count(seed, "'tool','project_mcp','project_"+name+"',") != 1 {
			t.Errorf("expected one project_mcp tool description for %s", name)
		}
	}
}

func TestManagementWriteToolSeed(t *testing.T) {
	fragments := defaultPrompts().Fragments
	for _, name := range []string{"project_mass_send", "project_run_writing_assistant", "project_get_mcp_operation_result", "mcp_adjust_tenant_credits", "mcp_test_ai_agent"} {
		if fragments[name] == "" {
			t.Errorf("missing %s", name)
		}
	}
}

func TestMiniappReleaseToolSeed(t *testing.T) {
	seed := managementSeed()
	for _, name := range []string{"list_mp_drafts", "import_and_commit_mp_code", "direct_commit_mp_code", "direct_import_and_commit_mp_code", "direct_submit_mp_audit", "direct_set_mp_auto_release"} {
		if strings.Count(seed, "'tool','project_mcp','project_"+name+"',") != 1 {
			t.Error(name)
		}
	}
}
