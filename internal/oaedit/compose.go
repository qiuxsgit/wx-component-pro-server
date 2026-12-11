package oaedit

import (
	"context"
	"encoding/json"
	"strings"
	"unicode/utf8"
)

func (a *Agent) compose(ctx context.Context, req Request, emit func(Event) error) error {
	var body strings.Builder
	var header string
	firstLine := true
	title := req.Title
	emitBody := func(text string) error {
		if text == "" {
			return nil
		}
		body.WriteString(text)
		return emit(Event{Type: "delta", Text: text})
	}
	err := a.stage(ctx, "write", req, emit, func(text string) error {
		if !firstLine {
			return emitBody(text)
		}
		header += text
		line := strings.TrimLeft(header, " \t\r\n")
		if line == "" {
			return nil
		}
		if !strings.HasPrefix(line, "{") {
			firstLine = false
			return emitBody(line)
		}
		metadata, rest, found := strings.Cut(line, "\n")
		if !found {
			return nil
		}
		firstLine = false
		var fields struct {
			Title     string `json:"title"`
			Digest    string `json:"digest"`
			ImageHint string `json:"image_hint"`
		}
		if json.Unmarshal([]byte(metadata), &fields) == nil {
			fields.Title = composeField(fields.Title, 32)
			fields.Digest = composeField(fields.Digest, 128)
			fields.ImageHint = composeField(fields.ImageHint, 500)
			if title == "" {
				title = fields.Title
			}
			if err := emit(Event{Type: "compose", Title: &fields.Title, Digest: &fields.Digest, ImageHint: &fields.ImageHint}); err != nil {
				return err
			}
		}
		return emitBody(rest)
	})
	if err != nil {
		return err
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
	return a.formatter.format(ctx, Request{Operation: "format", Title: title, Direction: req.Direction, Blocks: blocks}, emit)
}

func composeField(value string, maxRunes int) string {
	value = strings.Join(strings.Fields(value), " ")
	if utf8.RuneCountInString(value) <= maxRunes {
		return value
	}
	return string([]rune(value)[:maxRunes])
}
