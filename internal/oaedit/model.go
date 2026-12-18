// Package oaedit runs draft editing operations without access to WeChat credentials.
package oaedit

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	stageTimeout = 90 * time.Second
	TotalTimeout = 3 * stageTimeout
	maxInput     = 32768
	maxOutput    = 16384
)

type Model interface {
	Stream(context.Context, string, string, func(ModelDelta) error) error
}

type ModelDelta struct {
	Content   string `json:"content"`
	Reasoning string `json:"reasoning_content"`
}

type Block struct {
	ID   int    `json:"id"`
	Kind string `json:"kind"`
	Text string `json:"text"`
}

type ImageGenerationRequest struct {
	DraftID   int64  `json:"draft_id,string"`
	ArticleID string `json:"article_id"`
	RequestID string `json:"request_id"`
}

type ChatTurn struct {
	User  string `json:"user"`
	Reply string `json:"reply"`
}

type ChatSettings struct {
	Digest           string `json:"digest"`
	ContentSourceURL string `json:"content_source_url"`
	Comments         string `json:"comments"`
	HasCover         bool   `json:"has_cover"`
}

type Request struct {
	Assistant *AssistantInput `json:"assistant,omitempty"`
	Tools     AssistantTools  `json:"-"`
	Materials []ToolResult    `json:"materials,omitempty"`
	Turns     []AssistantTurn `json:"responses,omitempty"`

	AttachmentCount int                     `json:"attachment_count,omitempty"`
	ListItems       []int                   `json:"list_items,omitempty"`
	CanDeleteText   bool                    `json:"can_delete_text,omitempty"`
	CanReplaceImage bool                    `json:"can_replace_image,omitempty"`
	Settings        *ChatSettings           `json:"settings,omitempty"`
	Cursor          *int                    `json:"cursor,omitempty"`
	Skills          []string                `json:"skills,omitempty"`
	History         []ChatTurn              `json:"history,omitempty"`
	Guided          string                  `json:"guided,omitempty"`
	ImagePreviews   []string                `json:"image_previews,omitempty"`
	Operation       string                  `json:"operation"`
	Platform        bool                    `json:"platform,omitempty"`
	Title           string                  `json:"title,omitempty"`
	Blocks          []Block                 `json:"blocks,omitempty"`
	Selection       string                  `json:"selection,omitempty"`
	ContextHeading  string                  `json:"context_heading,omitempty"`
	ImageGeneration *ImageGenerationRequest `json:"image_generation,omitempty"`
	Direction       string                  `json:"direction,omitempty"`
	Instruction     string                  `json:"instruction,omitempty"`
}

type TextStyle struct {
	Bold       bool   `json:"bold,omitempty"`
	Italic     bool   `json:"italic,omitempty"`
	Underline  bool   `json:"underline,omitempty"`
	FontFamily string `json:"font_family,omitempty"`
	FontSize   int    `json:"font_size,omitempty"`
	Color      string `json:"color,omitempty"`
	Background string `json:"background,omitempty"`
}

type Highlight struct {
	Quote string `json:"quote"`
	TextStyle
}

type Change struct {
	Block *int   `json:"block"`
	Style string `json:"style,omitempty"`
	Level int    `json:"level,omitempty"`
	TextStyle
	Align       string      `json:"align,omitempty"`
	Border      string      `json:"border,omitempty"`
	Accent      string      `json:"accent,omitempty"`
	BorderColor string      `json:"border_color,omitempty"`
	Highlights  []Highlight `json:"highlights,omitempty"`
}

type Issue struct {
	Block       *int   `json:"block,omitempty"`
	Field       string `json:"field"`
	Kind        string `json:"kind"`
	Quote       string `json:"quote"`
	Reason      string `json:"reason"`
	Replacement string `json:"replacement,omitempty"`
}

type ImageRequest struct {
	Prompt         string `json:"prompt"`
	AfterParagraph int    `json:"after_paragraph"`
}

type ChatImageEdit struct {
	Mode   string `json:"mode"`
	Source *int   `json:"source"`
	Target *int   `json:"target,omitempty"`
}

type ChatDeleteText struct {
	Block *int   `json:"block"`
	Quote string `json:"quote"`
}

type Event struct {
	Questions []Question   `json:"questions,omitempty"`
	TaskID    string       `json:"task_id,omitempty"`
	Images    []Attachment `json:"images,omitempty"`

	ImagePositions []int  `json:"image_positions,omitempty"`
	Type           string `json:"type"`
	*ChatImageEdit
	*ChatDeleteText
	Skill            string          `json:"skill,omitempty"`
	Instruction      string          `json:"instruction,omitempty"`
	Stage            string          `json:"stage,omitempty"`
	Text             string          `json:"text,omitempty"`
	Changes          *[]Change       `json:"changes,omitempty"`
	Issues           *[]Issue        `json:"issues,omitempty"`
	Code             string          `json:"code,omitempty"`
	Message          string          `json:"message,omitempty"`
	Title            *string         `json:"title,omitempty"`
	Digest           *string         `json:"digest,omitempty"`
	ContentSourceURL *string         `json:"content_source_url,omitempty"`
	Comments         string          `json:"comments,omitempty"`
	CoverPrompt      string          `json:"cover_prompt,omitempty"`
	ImageHint        *string         `json:"image_hint,omitempty"`
	ImageRequest     *ImageRequest   `json:"image_request,omitempty"`
	Credit           *CreditProgress `json:"credit,omitempty"`
}

type CreditProgress struct {
	Enabled bool    `json:"enabled"`
	Points  *string `json:"points"`
	Status  string  `json:"status"`
}

type AssetPatch struct {
	NamePresent    bool
	Name           string
	ContentPresent bool
	Content        string
}

type AssetUpsertResult struct {
	Asset   AgentAsset
	Version int
}

type AgentPatch struct {
	NamePresent              bool
	Name                     string
	RolePresent              bool
	Role                     string
	ProviderNamePresent      bool
	ProviderName             string
	ModelPresent             bool
	Model                    string
	ModelNamePresent         bool
	ModelName                string
	PersonaNamePresent       bool
	PersonaName              string
	WorkNamePresent          bool
	WorkName                 string
	RuleNamesPresent         bool
	RuleNames                []string
	SkillNamesPresent        bool
	SkillNames               []string
	EnabledPresent           bool
	Enabled                  bool
	ExpectedActiveIDPresent  bool
	ExpectedActiveID         *int64
	ExpectedProviderID       int64
	ExpectedProviderName     string
	ExpectedProviderBaseURL  string
	ExpectedProviderProtocol string
}

type StageError struct {
	Stage string
	Code  string
}

func (e *StageError) Error() string {
	switch e.Code {
	case "material_limit":
		return "本次查阅已达到上限，请缩小引用范围或精简项目档案。"
	case "material_access":
		return "资料不可用或超出当前授权，请重新选择。"
	case "timeout":
		return "AI 请求超时，请重试。"
	case "compose_requires_empty":
		return "当前已有正文。请选中要修改的文字后使用「改稿」，或在空白稿中使用「AI 成稿」。"
	case "invalid_output":
		return "AI 返回的内容格式无效，请重试。"
	case "credits_pending":
		return "本次 AI 用量待核对，操作已停止。"
	case "credits_insufficient":
		return "工作空间 AI 点数不足，已停止生成。"
	case "price_changed":
		return "AI 定价已变更，请重新发起操作。"
	case "price_unavailable":
		return "当前模型定价不可用，请联系平台管理员。"
	case "empty":
		return "未生成内容，请重试。"
	default:
		return "AI 暂时无法完成编辑，请重试。"
	}
}

func Validate(req Request) error {
	if req.Operation != "chat" && (req.Skills != nil || req.History != nil || req.Cursor != nil || req.Settings != nil || req.CanReplaceImage || req.CanDeleteText) {
		return errors.New("仅对话操作支持技能列表、对话记录、文章设置、光标位置、正文删除和换图附件")
	}
	if req.AttachmentCount < 0 || req.AttachmentCount > 4 || req.AttachmentCount > 0 && req.Operation != "chat" {
		return errors.New("对话附图数量无效")
	}
	for i, id := range req.ListItems {
		if req.Operation != "format" || !req.Platform || id < 0 || id >= len(req.Blocks) || req.Blocks[id].ID != id || i > 0 && id <= req.ListItems[i-1] {
			return errors.New("列表项位置无效")
		}
	}
	if err := validateGuided(req); err != nil {
		return err
	}
	switch req.Operation {
	case "chat":
		if err := validateChat(req); err != nil {
			return err
		}
	case "write", "continue", "draft", "compose":
		if strings.TrimSpace(req.Instruction) == "" && req.Operation != "continue" && len(req.ImagePreviews) == 0 {
			return errors.New("请填写写作或续写要求")
		}
	case "format", "review":
		if len(req.Blocks) == 0 && (req.Operation == "format" || strings.TrimSpace(req.Title) == "") {
			return errors.New("请先填写正文")
		}
	default:
		return errors.New("不支持的 AI 编辑操作")
	}
	if (req.Operation == "draft" || req.Operation == "compose") && (len(req.Blocks) > 0 || req.Selection != "") {
		return errors.New("请在空白正文中生成初稿")
	}
	if req.Operation == "continue" && strings.TrimSpace(req.Title+req.ContextHeading) == "" && len(req.Blocks) == 0 {
		return errors.New("请先写标题或正文，再续写")
	}
	n := assistantSize(req)
	for _, value := range []string{req.Title, req.Direction, req.Instruction, req.Selection, req.ContextHeading} {
		n += utf8.RuneCountInString(value)
	}
	if req.Settings != nil {
		n += utf8.RuneCountInString(req.Settings.Digest) + utf8.RuneCountInString(req.Settings.ContentSourceURL)
	}
	for _, turn := range req.History {
		n += utf8.RuneCountInString(turn.User) + utf8.RuneCountInString(turn.Reply)
	}
	last := -1
	for _, block := range req.Blocks {
		if block.ID <= last || !validBlockKind(block.Kind, req.Operation) {
			return errors.New("正文分段无效")
		}
		last = block.ID
		n += utf8.RuneCountInString(block.Text)
	}
	if n > maxInput || len(req.Blocks) > maxInput {
		if len(req.Materials) > 0 {
			return &StageError{"chat", "material_limit"}
		}
		return errors.New("提交的内容过长，请缩小范围后重试")
	}
	return nil
}

func validBlockKind(kind, operation string) bool {
	switch kind {
	case "image":
		return operation == "chat"
	case "paragraph", "heading", "blockquote", "bulletList", "orderedList", "codeBlock", "other":
		return true
	}
	return false
}
