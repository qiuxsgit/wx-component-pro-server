package oaedit

import (
	"context"
	"encoding/json"
	"strings"
	"unicode/utf8"
)

func (a *Agent) compose(ctx context.Context, req Request, emit func(Event) error) error {
	var body strings.Builder
	var header strings.Builder
	firstLine := true
	var question string
	title := req.Title
	emitBody := func(text string) error {
		if text == "" {
			return nil
		}
		body.WriteString(text)
		return emit(Event{Type: "delta", Text: text})
	}
	err := a.stage(ctx, "write", req, emit, func(text string) error {
		if question != "" {
			return nil
		}
		if !firstLine {
			return emitBody(text)
		}
		header.WriteString(text)
		line := strings.TrimLeft(header.String(), " \t\r\n")
		if line == "" {
			return nil
		}
		if !strings.HasPrefix(line, "{") {
			if req.Guided != "" {
				return &StageError{"write", "invalid_output"}
			}
			firstLine = false
			return emitBody(line)
		}
		metadata, rest, found := strings.Cut(line, "\n")
		if !found {
			return nil
		}
		firstLine = false
		var fields struct {
			Question       string        `json:"question"`
			ImagePositions []int         `json:"image_positions"`
			Title          string        `json:"title"`
			Digest         string        `json:"digest"`
			ImageHint      string        `json:"image_hint"`
			ImageRequest   *ImageRequest `json:"image_request"`
		}
		if json.Unmarshal([]byte(metadata), &fields) == nil {
			if req.Guided == "ask" && strings.TrimSpace(fields.Question) != "" {
				question = composeField(fields.Question, 300)
				return nil
			}
			if req.Guided != "" && strings.TrimSpace(fields.Title) == "" {
				return &StageError{"write", "invalid_output"}
			}
			if len(fields.ImagePositions) > 4 {
				fields.ImagePositions = fields.ImagePositions[:4]
			}
			fields.Title = composeField(fields.Title, 32)
			fields.Digest = composeField(fields.Digest, 128)
			fields.ImageHint = composeField(fields.ImageHint, 500)
			if fields.ImageRequest != nil {
				fields.ImageRequest.Prompt = composeField(fields.ImageRequest.Prompt, 2400)
				if fields.ImageRequest.AfterParagraph < 1 {
					fields.ImageRequest = nil
				}
			}
			if title == "" {
				title = fields.Title
			}
			if err := emit(Event{Type: "compose", Title: &fields.Title, Digest: &fields.Digest, ImageHint: &fields.ImageHint, ImageRequest: fields.ImageRequest, ImagePositions: fields.ImagePositions}); err != nil {
				return err
			}
		} else if req.Guided != "" {
			return &StageError{"write", "invalid_output"}
		}
		return emitBody(rest)
	})
	if err != nil {
		return err
	}
	// A question-only response need not end in a newline.
	if firstLine && req.Guided == "ask" {
		var reply struct {
			Question string `json:"question"`
		}
		if json.Unmarshal([]byte(header.String()), &reply) == nil {
			question = composeField(reply.Question, 300)
		}
	}
	if question != "" {
		return emit(Event{Type: "question", Text: question})
	}
	var blocks []Block
	for _, paragraph := range paragraphBreak.Split(body.String(), -1) {
		paragraph = strings.Join(strings.Fields(paragraph), " ")
		if paragraph != "" {
			blocks = append(blocks, Block{ID: len(blocks), Kind: "paragraph", Text: paragraph})
		}
	}
	if len(blocks) == 0 {
		return &StageError{"write", "empty"}
	}
	if a.formatter == nil {
		return &StageError{"format", "provider"}
	}
	return a.formatter.format(ctx, Request{
		Operation: "format", Platform: req.Platform, Title: title, Blocks: blocks,
		Direction: req.Direction, Instruction: req.Instruction,
	}, emit)
}

func composeField(value string, maxRunes int) string {
	value = strings.Join(strings.Fields(value), " ")
	if utf8.RuneCountInString(value) <= maxRunes {
		return value
	}
	return string([]rune(value)[:maxRunes])
}
