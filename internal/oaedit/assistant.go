package oaedit

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

type Reference struct {
	ProjectID int64 `json:"project_id,string"`
	NodeID    int64 `json:"node_id,string"`
}

type AssistantInput struct {
	Conversation string      `json:"conversation"`
	Article      string      `json:"article"`
	Revision     string      `json:"revision"`
	Manual       string      `json:"manual,omitempty"`
	Refs         []Reference `json:"refs,omitempty"`
	Vision       bool        `json:"vision,omitempty"`
	TaskID       string      `json:"task_id,omitempty"`
	Answers      []Answer    `json:"answers,omitempty"`
}

// A missing node_id must never be interpreted as the project's root.
func (in *AssistantInput) UnmarshalJSON(raw []byte) error {
	type plain AssistantInput
	var body struct {
		*plain
		Refs []struct {
			ProjectID int64  `json:"project_id,string"`
			NodeID    *int64 `json:"node_id,string"`
		} `json:"refs"`
	}
	body.plain = (*plain)(in)
	if err := json.Unmarshal(raw, &body); err != nil {
		return err
	}
	in.Refs = nil
	for _, r := range body.Refs {
		if r.ProjectID <= 0 || r.NodeID == nil || *r.NodeID < 0 {
			return errors.New("invalid reference")
		}
		in.Refs = append(in.Refs, Reference{ProjectID: r.ProjectID, NodeID: *r.NodeID})
	}
	return nil
}

type Question struct {
	ID      string   `json:"id"`
	Text    string   `json:"text"`
	Kind    string   `json:"kind"`
	Options []Option `json:"options,omitempty"`
}
type Option struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Detail      string `json:"detail,omitempty"`
	Recommended bool   `json:"recommended,omitempty"`
}
type Answer struct {
	ID       string   `json:"id"`
	Selected []string `json:"selected,omitempty"`
	Text     string   `json:"text,omitempty"`
}
type AssistantTurn struct {
	Questions []Question `json:"questions"`
	Answers   []Answer   `json:"answers"`
}
type ToolCall struct {
	Reference
	Name   string `json:"name"`
	Query  string `json:"query,omitempty"`
	Offset int    `json:"offset,omitempty"`
}
type ToolResult struct {
	ToolCall
	Status    string     `json:"status,omitempty"`
	NameLabel string     `json:"-"`
	Text      string     `json:"text,omitempty"`
	Items     []Material `json:"items,omitempty"`
	More      bool       `json:"more,omitempty"`
}
type Material struct {
	Reference
	Name        string            `json:"name"`
	Kind        string            `json:"kind"`
	ParentID    int64             `json:"parent_id,string,omitempty"`
	Description string            `json:"description,omitempty"`
	Profile     map[string]string `json:"profile,omitempty"`
	Version     int               `json:"version,omitempty"`
}
type Attachment struct {
	Reference
	After   int `json:"after_paragraph"`
	Version int `json:"version"`
}

type AssistantTools interface {
	Recheck(context.Context, []ToolResult) error
	Browse(context.Context, ToolCall) (ToolResult, string, error)
	Pause(context.Context, []Question) (string, error)
	CheckImages(context.Context, []Attachment) error
}

const MaxChatRounds = 8

func validQuestions(qs []Question) bool {
	if len(qs) == 0 || len(qs) > 6 {
		return false
	}
	seen := map[string]bool{}
	for _, q := range qs {
		if !slices.Contains([]string{"single", "multiple", "text"}, q.Kind) || q.ID == "" || seen[q.ID] || strings.TrimSpace(q.Text) == "" || len(q.Options) > 10 ||
			(q.Kind == "text") != (len(q.Options) == 0) {
			return false
		}
		seen[q.ID] = true
		ids := map[string]bool{}
		for _, o := range q.Options {
			if ids[o.ID] || o.ID == "" || strings.TrimSpace(o.Label) == "" {
				return false
			}
			ids[o.ID] = true
		}
	}
	return true
}

var repeatedTool = regexp.MustCompile(`^(\{[^{}]+\})[^{}<]*(\{[^{}]+\})$`)
var dsmlTool = regexp.MustCompile(`(?s)^<｜｜DSML｜｜ calls>\s*<｜｜DSML｜｜ invoke name="tool">\s*(.*?)\s*</｜｜DSML｜｜ invoke>\s*</｜｜DSML｜｜ calls>$`)
var dsmlParameter = regexp.MustCompile(`^<｜｜DSML｜｜ parameter name="(name|project_id|node_id|query|offset)" string="(?:true|false)">([^<]*)</｜｜DSML｜｜ parameter>\s*`)

// DeepSeek 有时重复同一个查阅请求，或把它写成 DSML。只恢复单个只读工具，仍走正常授权检查。
func recoverProjectTool(body string) (ToolCall, bool) {
	if pair := repeatedTool.FindStringSubmatch(body); pair != nil && pair[1] == pair[2] {
		var call struct {
			Type string `json:"type"`
			ToolCall
		}
		decoder := json.NewDecoder(strings.NewReader(pair[1]))
		decoder.DisallowUnknownFields()
		err := decoder.Decode(&call)
		return call.ToolCall, err == nil && call.Type == "tool"
	}
	match := dsmlTool.FindStringSubmatch(body)
	if match == nil {
		return ToolCall{}, false
	}
	params := map[string]string{}
	for rest := match[1]; rest != ""; {
		part := dsmlParameter.FindStringSubmatch(rest)
		if part == nil {
			return ToolCall{}, false
		}
		if _, duplicate := params[part[1]]; duplicate {
			return ToolCall{}, false
		}
		params[part[1]] = part[2]
		rest = rest[len(part[0]):]
	}
	call := ToolCall{Name: params["name"], Query: params["query"]}
	var err error
	call.ProjectID, err = strconv.ParseInt(params["project_id"], 10, 64)
	if err != nil || call.ProjectID <= 0 {
		return ToolCall{}, false
	}
	if node, ok := params["node_id"]; ok {
		if call.NodeID, err = strconv.ParseInt(node, 10, 64); err != nil || call.NodeID < 0 {
			return ToolCall{}, false
		}
	}
	if offset, ok := params["offset"]; ok {
		call.Offset, err = strconv.Atoi(offset)
	}
	return call, err == nil
}

func (a *Agent) assistantChat(ctx context.Context, req Request, emit func(Event) error) error {
	invalid := &StageError{"chat", "invalid_output"}
	input := *req.Assistant
	req.Assistant = &input
	progress := ""
	for round := 0; round < MaxChatRounds; round++ {
		if err := Validate(req); err != nil {
			return &StageError{"chat", "material_limit"}
		}
		if err := req.Tools.Recheck(ctx, req.Materials); err != nil {
			return err
		}
		if progress != "" {
			if err := emit(Event{Type: "material", Text: progress}); err != nil {
				return err
			}
			progress = ""
		}
		var text strings.Builder
		if err := a.stage(ctx, "chat", req, emit, func(s string) error { text.WriteString(s); return nil }); err != nil {
			var failure *StageError
			if len(req.ImagePreviews) > 0 && req.Assistant.Vision && !req.CanDeleteText && errors.As(err, &failure) && failure.Code == "image_rejected" {
				req.ImagePreviews = nil
				req.Assistant.Vision = false
				if err := emit(Event{Type: "material", Text: "模型未接受图片，已关闭本轮识图，继续使用文字资料。"}); err != nil {
					return err
				}
				continue
			}
			return err
		}
		var result struct {
			Type      string     `json:"type"`
			Text      string     `json:"text"`
			Questions []Question `json:"questions"`
			ToolCall
			Images      json.RawMessage `json:"images"`
			Skill       string          `json:"skill"`
			Instruction string          `json:"instruction"`
		}
		body := strings.TrimSpace(text.String())
		// 部分模型把整个 JSON 对象包在 Markdown 代码块里，仍只接受单个对象。
		if tag, rest, ok := strings.Cut(body, "\n"); ok && (strings.TrimSpace(tag) == "```json" || strings.TrimSpace(tag) == "```") {
			if inner, closed := strings.CutSuffix(rest, "```"); closed {
				body = inner
			}
		}
		if json.Unmarshal([]byte(body), &result) != nil {
			call, ok := recoverProjectTool(body)
			if !ok {
				return recoverChatReply(body, emit)
			}
			result.Type, result.ToolCall = "tool", call
		}
		switch result.Type {
		case "tool":
			if !slices.Contains([]string{"list_files", "search_files", "read_file", "view_image"}, result.Name) || result.Offset < 0 || result.Offset > 1<<20 || len(result.Query) > 512 {
				return invalid
			}
			if result.Name == "view_image" && (!req.Assistant.Vision || req.CanDeleteText) {
				if err := emit(Event{Type: "material", Text: "当前未开启项目识图，继续使用文字资料。"}); err != nil {
					return err
				}
				req.Assistant.Vision = false
				req.Materials = append(req.Materials, ToolResult{ToolCall: result.ToolCall, Status: "vision_disabled"})
				continue
			}
			res, preview, err := req.Tools.Browse(ctx, result.ToolCall)
			if err != nil {
				return err
			}
			if preview != "" {
				if len(req.ImagePreviews) >= 4 {
					return &StageError{"chat", "material_limit"}
				}
				req.ImagePreviews = append(req.ImagePreviews, preview)
			}
			progress = res.NameLabel
			req.Materials = append(req.Materials, res)

			continue
		case "clarify", "request_access", "ask_user":
			qs := result.Questions
			if result.Type != "ask_user" {
				if strings.TrimSpace(result.Text) == "" {
					return invalid
				}
				qs = []Question{{ID: "answer", Kind: "text", Text: result.Text}}
				if result.Type == "request_access" {
					qs[0].Kind = "access"
				}
			} else if !validQuestions(qs) {
				return invalid
			}
			id, err := req.Tools.Pause(ctx, qs)
			if err != nil {
				return err
			}
			return emit(Event{Type: "questions", Questions: qs, TaskID: id})
		case "action":
			if result.Skill == "compose" && len(req.Blocks) > 0 && !slices.Contains(req.Skills, "compose") {
				return &StageError{"chat", "compose_requires_empty"}
			}
			if req.Assistant.Manual != "" && req.Assistant.Manual != result.Skill || !slices.Contains(req.Skills, result.Skill) || strings.TrimSpace(result.Instruction) == "" {
				return invalid
			}
			// 改稿只预览文字，不执行模型附带的插图操作。
			var images []Attachment
			if result.Skill != "rewrite" && result.Images != nil {
				if json.Unmarshal(result.Images, &images) != nil || len(images) > 4 {
					return invalid
				}
			}
			if len(images) > 0 {
				if !slices.Contains([]string{"compose", "write", "continue"}, result.Skill) {
					return invalid
				}
				if err := req.Tools.CheckImages(ctx, images); err != nil {
					return err
				}
			}
			return emit(Event{Type: "action", Skill: result.Skill, Instruction: result.Instruction, Images: images})
		}
		if req.Assistant.Manual != "" && result.Type != "reply" {
			return invalid
		}
		return chatResult(body, req, emit)
	}
	return &StageError{"chat", "material_limit"}
}
func assistantSize(req Request) int {
	if req.Assistant == nil {
		return 0
	}
	in := *req.Assistant
	if len(req.Turns) > 0 {
		in.Answers = nil
		in.TaskID = ""
	}
	data, _ := json.Marshal([]any{req.Materials, req.Turns, in})
	return utf8.RuneCount(data)
}
