package oaedit

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/sqlscript"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

type documentBaselineResource struct {
	ID      int64
	Kind    string
	Name    string
	Content string
}

type documentBaselineAgent struct {
	ID      int64
	RoleID  int64
	Name    string
	Persona int64
	Work    int64
	Rules   []int64
	Skills  []int64
}

type documentBaselineAgentFile struct {
	Name         string
	Role         string
	ProviderName string
	Model        string
	ModelName    string
	PersonaName  string
	WorkName     string
	RuleNames    []string
	SkillNames   []string
	Enabled      bool
}

func TestDocumentBaseline(t *testing.T) {
	root := os.Getenv("WXCP_WORKSPACE_ROOT")
	if root == "" {
		t.Skip("workspace baseline acceptance requires WXCP_WORKSPACE_ROOT")
	}
	docsDir := filepath.Join(root, "docs", "ai-agents")
	sqlPath := filepath.Join(root, "wx-component-pro-server", "sqls", "develop", "develop.sql")
	if _, err := os.Stat(docsDir); err != nil {
		t.Fatalf("workspace Agent documents unavailable: %v", err)
	}
	seed, err := parsePromptSeed(sqlPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(seed) != 14 {
		t.Fatalf("parsed %d prompt seed rows, want 14", len(seed))
	}
	for _, resource := range seed {
		path := filepath.Join(docsDir, resourcePath(resource))
		doc, err := readMarkdownResource(path)
		if err != nil {
			t.Fatalf("read %s (id=%d kind=%q name=%q): %v", path, resource.ID, resource.Kind, resource.Name, err)
		}
		if doc["name"] != resource.Name || doc["kind"] != resource.Kind {
			t.Errorf("%s front matter = name %q kind %q, want name %q kind %q", path, doc["name"], doc["kind"], resource.Name, resource.Kind)
		}
		if normalizeDocumentBody(doc["body"]) != normalizeDocumentBody(resource.Content) {
			t.Errorf("%s body differs from SQL seed", path)
		}
	}

	agents, err := parseAgentSeed(sqlPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(agents) != 4 {
		t.Fatalf("parsed %d Agent seed rows, want 4", len(agents))
	}
	byResource := make(map[string]documentBaselineResource, len(seed))
	for _, resource := range seed {
		byResource[resource.Kind+"/"+resource.Name] = resource
	}
	for _, path := range []string{"writer.yaml", "formatter.yaml", "continuer.yaml", "reviewer.yaml"} {
		doc, err := readAgentYAML(filepath.Join(docsDir, "agents", path))
		if err != nil {
			t.Fatal(err)
		}
		if doc.ProviderName != "${AI_PROVIDER_NAME}" || doc.Model != "${AI_MODEL_ID}" || doc.ModelName != "${AI_MODEL_ID}" {
			t.Errorf("%s deployment placeholders are not preserved: provider=%q model=%q model_name=%q", path, doc.ProviderName, doc.Model, doc.ModelName)
		}
		if !doc.Enabled {
			t.Errorf("%s must seed an enabled Agent", path)
		}
		agent, ok := findBaselineAgent(agents, doc.Name)
		if !ok {
			t.Fatalf("%s Agent %q is absent from SQL seed", path, doc.Name)
		}
		if role, ok := roleID(doc.Role); !ok || agent.RoleID != role {
			t.Errorf("%s role=%q maps to SQL role %d, got %d", path, doc.Role, role, agent.RoleID)
		}
		assertResourceReference(t, path, byResource, "persona", doc.PersonaName, agent.Persona)
		assertResourceReference(t, path, byResource, "work", doc.WorkName, agent.Work)
		assertOrderedResourceReferences(t, path, byResource, "rule", doc.RuleNames, agent.Rules)
		assertOrderedResourceReferences(t, path, byResource, "skill", doc.SkillNames, agent.Skills)
	}

	writer, err := readAgentYAML(filepath.Join(docsDir, "agents", "writer.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	writerAgent, _ := findBaselineAgent(agents, writer.Name)
	expectedWriterPrompt := composeBaselinePrompt(byResource, writer)
	actualWriterPrompt := composeSeedPrompt(seed, writerAgent)
	if expectedWriterPrompt != actualWriterPrompt {
		t.Fatal("composite writer prompt differs from the ordered SQL composition")
	}

	t.Run("isolated MySQL seed", func(t *testing.T) {
		db := testdb.Open(t)
		for _, resource := range seed {
			var kind, name, content string
			if err := db.QueryRowContext(t.Context(), `SELECT kind,name,COALESCE(content,'') FROM oa_prompt WHERE id=?`, resource.ID).Scan(&kind, &name, &content); err != nil {
				t.Fatalf("read prompt %d: %v", resource.ID, err)
			}
			if kind != resource.Kind || name != resource.Name || normalizeDocumentBody(content) != normalizeDocumentBody(resource.Content) {
				t.Errorf("database prompt %d = (%q,%q), want (%q,%q)", resource.ID, kind, name, resource.Kind, resource.Name)
			}
		}
		for _, expected := range agents {
			var roleID, persona, work int64
			var rulesJSON, skillsJSON []byte
			var name string
			if err := db.QueryRowContext(t.Context(), `SELECT role_id,name,persona_id,work_id,rule_ids,skill_ids FROM oa_ai_agent WHERE id=?`, expected.ID).Scan(&roleID, &name, &persona, &work, &rulesJSON, &skillsJSON); err != nil {
				t.Fatalf("read Agent %d: %v", expected.ID, err)
			}
			var rules, skills []int64
			if err := json.Unmarshal(rulesJSON, &rules); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(skillsJSON, &skills); err != nil {
				t.Fatal(err)
			}
			if roleID != expected.RoleID || name != expected.Name || persona != expected.Persona || work != expected.Work || !equalInt64s(rules, expected.Rules) || !equalInt64s(skills, expected.Skills) {
				t.Errorf("database Agent %d composition differs from SQL seed", expected.ID)
			}
		}
	})
}

func TestDocumentBaselineSQLReplayPreservesRuntimeChanges(t *testing.T) {
	root := os.Getenv("WXCP_WORKSPACE_ROOT")
	if root == "" || os.Getenv(testdb.DSNEnv) == "" {
		t.Skip("workspace baseline acceptance requires WXCP_WORKSPACE_ROOT and WXC_TEST_DSN")
	}
	db := testdb.Open(t)
	var databaseName string
	if err := db.QueryRowContext(t.Context(), `SELECT DATABASE()`).Scan(&databaseName); err != nil {
		t.Fatal(err)
	}
	statements, err := agentBaselineMigrationStatements(t, filepath.Join(root, "wx-component-pro-server", "sqls", "develop", "develop.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sqlscript.Execute(t.Context(), db, databaseName, statements, io.Discard); err != nil {
		t.Fatalf("first Agent migration replay: %v", err)
	}
	const customPrompt = "测试环境的自定义材料规则"
	const customAgent = "测试环境自定义 Agent"
	testdb.Exec(t, db, `UPDATE oa_prompt SET content=? WHERE id=-42`, customPrompt)
	testdb.Exec(t, db, `UPDATE oa_prompt SET content=NULL WHERE id=-22`)
	testdb.Exec(t, db, `UPDATE oa_ai_agent SET name=? WHERE id=-11`, customAgent)
	var customRoleID, activeAgentID sql.NullInt64
	if err := db.QueryRowContext(t.Context(), `SELECT role_id,active_agent_id FROM oa_ai_agent a JOIN oa_ai_role r ON r.id=a.role_id WHERE a.id=-11`).Scan(&customRoleID, &activeAgentID); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlscript.Execute(t.Context(), db, databaseName, statements, io.Discard); err != nil {
		t.Fatalf("second Agent migration replay: %v", err)
	}
	var content sql.NullString
	if err := db.QueryRowContext(t.Context(), `SELECT content FROM oa_prompt WHERE id=-42`).Scan(&content); err != nil {
		t.Fatal(err)
	}
	if !content.Valid || content.String != customPrompt {
		t.Fatalf("custom prompt was overwritten: valid=%v content=%q", content.Valid, content.String)
	}
	var tombstone sql.NullString
	if err := db.QueryRowContext(t.Context(), `SELECT content FROM oa_prompt WHERE id=-22`).Scan(&tombstone); err != nil {
		t.Fatal(err)
	}
	if tombstone.Valid {
		t.Fatalf("tombstoned prompt was restored: %q", tombstone.String)
	}
	var gotName string
	var gotRoleID int64
	var gotActiveAgentID sql.NullInt64
	if err := db.QueryRowContext(t.Context(), `SELECT a.name,a.role_id,r.active_agent_id FROM oa_ai_agent a JOIN oa_ai_role r ON r.id=a.role_id WHERE a.id=-11`).Scan(&gotName, &gotRoleID, &gotActiveAgentID); err != nil {
		t.Fatal(err)
	}
	if gotName != customAgent || !customRoleID.Valid || gotRoleID != customRoleID.Int64 || gotActiveAgentID.Valid != activeAgentID.Valid || gotActiveAgentID.Int64 != activeAgentID.Int64 {
		t.Fatalf("custom Agent changed: name=%q role=%d", gotName, gotRoleID)
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func agentBaselineMigrationStatements(t *testing.T, path string) ([]sqlscript.Statement, error) {
	t.Helper()
	data := mustReadFile(t, path)
	const marker = "-- Role-based AI agents."
	section, ok := between(string(data), marker, "COMMIT;")
	if !ok {
		return nil, fmt.Errorf("Agent migration transaction not found")
	}
	return sqlscript.Split([]byte(section + "COMMIT;"))
}

func resourcePath(resource documentBaselineResource) string {
	file := map[string]string{
		"撰稿编辑人设": "writer.md", "排版编辑人设": "formatter.md", "接稿编辑人设": "continuer.md", "审稿编辑人设": "reviewer.md",
		"写文案工作内容": "writer.md", "排版工作内容": "formatter.md", "续写工作内容": "continuer.md", "审稿工作内容": "reviewer.md",
		"材料与事实": "material-and-facts.md", "公众号中文表达": "chinese-expression.md",
		"写文案技能": "writing.md", "排版技能": "formatting.md", "续写技能": "continuing.md", "审稿技能": "reviewing.md",
	}
	folder := map[string]string{"persona": "personas", "work": "works", "rule": "rules", "skill": "skills"}[resource.Kind]
	return filepath.Join(folder, file[resource.Name])
}

func parsePromptSeed(path string) (map[int64]documentBaselineResource, error) {
	source, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read SQL seed: %w", err)
	}
	block, ok := between(string(source), "INSERT INTO oa_prompt (id,kind,stage,name,current_version_id,content)", ") s WHERE @wxcp_seed_ai_roles")
	if !ok {
		return nil, fmt.Errorf("SQL prompt seed block not found")
	}
	block = strings.TrimSpace(block[strings.Index(block, "FROM (")+len("FROM ("):])
	block = strings.TrimPrefix(block, "SELECT ")
	rows := splitSQLUnion(block)
	vars := parseSQLVariables(string(source))
	out := make(map[int64]documentBaselineResource, len(rows))
	for _, row := range rows {
		fields := splitSQLFields(row)
		if len(fields) != 4 {
			return nil, fmt.Errorf("prompt seed row has %d fields: %s", len(fields), row)
		}
		id, err := parseSQLInt(fields[0])
		if err != nil {
			return nil, err
		}
		kind := parseSQLString(fields[1])
		name := parseSQLString(fields[2])
		content := strings.TrimSpace(fields[3])
		if strings.HasPrefix(content, "@") {
			name := strings.TrimPrefix(strings.TrimSpace(strings.TrimSuffix(content, " AS content")), "@")
			content = vars[name]
		} else {
			content = parseSQLString(content)
		}
		out[id] = documentBaselineResource{ID: id, Kind: kind, Name: name, Content: content}
	}
	return out, nil
}

func parseAgentSeed(path string) ([]documentBaselineAgent, error) {
	source, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read SQL seed: %w", err)
	}
	block, ok := between(string(source), "INSERT INTO oa_ai_agent (id,role_id,name,provider_id,model,model_name,persona_id,work_id,rule_ids,skill_ids)", ") r CROSS JOIN")
	if !ok {
		return nil, fmt.Errorf("SQL Agent seed block not found")
	}
	block = strings.TrimSpace(block[strings.Index(block, "FROM (")+len("FROM ("):])
	block = strings.TrimPrefix(block, "SELECT ")
	rows := splitSQLUnion(block)
	out := make([]documentBaselineAgent, 0, len(rows))
	for _, row := range rows {
		fields := splitSQLFields(row)
		if len(fields) != 6 {
			return nil, fmt.Errorf("Agent seed row has %d fields: %s", len(fields), row)
		}
		roleID, err := parseSQLInt(fields[0])
		if err != nil {
			return nil, err
		}
		persona, err := parseSQLInt(fields[2])
		if err != nil {
			return nil, err
		}
		work, err := parseSQLInt(fields[3])
		if err != nil {
			return nil, err
		}
		var rules []int64
		if err := json.Unmarshal([]byte(parseSQLString(fields[4])), &rules); err != nil {
			return nil, err
		}
		skill, err := parseSQLInt(fields[5])
		if err != nil {
			return nil, err
		}
		out = append(out, documentBaselineAgent{ID: roleID - 10, RoleID: roleID, Name: parseSQLString(fields[1]), Persona: persona, Work: work, Rules: rules, Skills: []int64{skill}})
	}
	return out, nil
}

func parseSQLVariables(source string) map[string]string {
	out := make(map[string]string)
	for _, name := range []string{"wxcp_writer_persona", "wxcp_chinese_style", "wxcp_writer_skill", "wxcp_layout_skill", "wxcp_continue_skill", "wxcp_review_skill"} {
		prefix := "SET @" + name + " = '"
		start := strings.Index(source, prefix)
		if start < 0 {
			continue
		}
		start += len(prefix)
		end := start
		for end < len(source) {
			if source[end] == '\'' {
				if end+1 < len(source) && source[end+1] == '\'' {
					end += 2
					continue
				}
				break
			}
			end++
		}
		raw := source[start:end]
		out[name] = strings.ReplaceAll(raw, "''", "'")
	}
	return out
}

func splitSQLUnion(source string) []string {
	var out []string
	start := 0
	quoted := false
	for i := 0; i < len(source); i++ {
		switch source[i] {
		case '\'':
			if quoted && i+1 < len(source) && source[i+1] == '\'' {
				i++
				continue
			}
			quoted = !quoted
		}
		if !quoted && strings.HasPrefix(source[i:], "UNION ALL") {
			out = append(out, strings.TrimSpace(source[start:i]))
			i += len("UNION ALL") - 1
			for i+1 < len(source) && (source[i+1] == ' ' || source[i+1] == '\n' || source[i+1] == '\r' || source[i+1] == '\t') {
				i++
			}
			start = i + 1
		}
	}
	out = append(out, strings.TrimSpace(source[start:]))
	return out
}

func splitSQLFields(source string) []string {
	var out []string
	start := 0
	quoted := false
	for i := 0; i < len(source); i++ {
		switch source[i] {
		case '\'':
			if quoted && i+1 < len(source) && source[i+1] == '\'' {
				i++
				continue
			}
			quoted = !quoted
		case ',':
			if !quoted {
				out = append(out, strings.TrimSpace(source[start:i]))
				start = i + 1
			}
		}
	}
	out = append(out, strings.TrimSpace(source[start:]))
	return out
}

func parseSQLInt(value string) (int64, error) {
	value = strings.TrimSpace(strings.SplitN(value, " AS ", 2)[0])
	value = strings.TrimPrefix(value, "SELECT ")
	return strconv.ParseInt(value, 10, 64)
}

func parseSQLString(value string) string {
	value = strings.TrimSpace(strings.SplitN(value, " AS ", 2)[0])
	if strings.HasPrefix(value, "'") && strings.HasSuffix(value, "'") {
		return strings.ReplaceAll(value[1:len(value)-1], "''", "'")
	}
	return value
}

func between(source, start, end string) (string, bool) {
	i := strings.Index(source, start)
	if i < 0 {
		return "", false
	}
	i += len(start)
	j := strings.Index(source[i:], end)
	if j < 0 {
		return "", false
	}
	return source[i : i+j], true
}

func readMarkdownResource(path string) (map[string]string, error) {
	source, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	text := strings.ReplaceAll(strings.ReplaceAll(string(source), "\r\n", "\n"), "\r", "\n")
	if !strings.HasPrefix(text, "---\n") {
		return nil, fmt.Errorf("%s has no front matter", path)
	}
	end := strings.Index(text[len("---\n"):], "\n---\n")
	if end < 0 {
		return nil, fmt.Errorf("%s has unterminated front matter", path)
	}
	end += len("---\n")
	out := map[string]string{"body": text[end+len("\n---\n"):]}
	for _, line := range strings.Split(text[len("---\n"):end], "\n") {
		key, value, ok := strings.Cut(line, ":")
		if ok {
			out[strings.TrimSpace(key)] = strings.TrimSpace(value)
		}
	}
	return out, nil
}

func readAgentYAML(path string) (documentBaselineAgentFile, error) {
	source, err := os.ReadFile(path)
	if err != nil {
		return documentBaselineAgentFile{}, err
	}
	var out documentBaselineAgentFile
	var list *[]string
	for _, raw := range strings.Split(strings.ReplaceAll(string(source), "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "- ") && list != nil {
			*list = append(*list, strings.TrimSpace(strings.TrimPrefix(line, "- ")))
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			return out, fmt.Errorf("invalid YAML line %q", line)
		}
		list = nil
		value = strings.TrimSpace(value)
		switch strings.TrimSpace(key) {
		case "name":
			out.Name = value
		case "role":
			out.Role = value
		case "provider_name":
			out.ProviderName = value
		case "model":
			out.Model = value
		case "model_name":
			out.ModelName = value
		case "persona_name":
			out.PersonaName = value
		case "work_name":
			out.WorkName = value
		case "rule_names":
			list = &out.RuleNames
		case "skill_names":
			list = &out.SkillNames
		case "enabled":
			out.Enabled = value == "true"
		default:
			return out, fmt.Errorf("unknown YAML field %q", key)
		}
	}
	return out, nil
}

func normalizeDocumentBody(body string) string {
	return strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\r", "\n"))
}

func findBaselineAgent(agents []documentBaselineAgent, name string) (documentBaselineAgent, bool) {
	for _, agent := range agents {
		if agent.Name == name {
			return agent, true
		}
	}
	return documentBaselineAgent{}, false
}

func roleID(role string) (int64, bool) {
	roles := map[string]int64{"write": -1, "format": -2, "continue": -3, "review": -4}
	id, ok := roles[role]
	return id, ok
}

func assertResourceReference(t *testing.T, path string, resources map[string]documentBaselineResource, kind, name string, id int64) {
	t.Helper()
	resource, ok := resources[kind+"/"+name]
	if !ok || resource.ID != id {
		t.Errorf("%s %s reference %q resolves to SQL id %d, got %d", path, kind, name, resource.ID, id)
	}
}

func assertOrderedResourceReferences(t *testing.T, path string, resources map[string]documentBaselineResource, kind string, names []string, ids []int64) {
	t.Helper()
	if len(names) != len(ids) {
		t.Errorf("%s %s references have %d names and %d IDs", path, kind, len(names), len(ids))
		return
	}
	for i, name := range names {
		assertResourceReference(t, path, resources, kind, name, ids[i])
	}
}

func composeBaselinePrompt(resources map[string]documentBaselineResource, agent documentBaselineAgentFile) string {
	parts := []string{
		resources["persona/"+agent.PersonaName].Content,
		resources["work/"+agent.WorkName].Content,
	}
	for _, name := range agent.RuleNames {
		parts = append(parts, resources["rule/"+name].Content)
	}
	for _, name := range agent.SkillNames {
		parts = append(parts, resources["skill/"+name].Content)
	}
	return strings.Join(parts, "\n\n")
}

func composeSeedPrompt(seed map[int64]documentBaselineResource, agent documentBaselineAgent) string {
	parts := []string{seed[agent.Persona].Content, seed[agent.Work].Content}
	for _, id := range agent.Rules {
		parts = append(parts, seed[id].Content)
	}
	for _, id := range agent.Skills {
		parts = append(parts, seed[id].Content)
	}
	return strings.Join(parts, "\n\n")
}

func equalInt64s(left, right []int64) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}
