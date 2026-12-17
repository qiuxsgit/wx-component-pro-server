package oaedit

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image/jpeg"
	"strings"
)

func validateGuided(req Request) error {
	if req.Guided == "" && len(req.ImagePreviews) == 0 {
		return nil
	}
	compose := req.Operation == "compose" && (req.Guided == "ask" || req.Guided == "write")
	writing := (req.Operation == "write" || req.Operation == "continue") && req.Guided == ""
	screenshot := req.Operation == "chat" && (req.CanDeleteText || req.Tools != nil && req.Assistant.Vision) && req.Guided == ""
	if (!compose && !writing && !screenshot) || len(req.ImagePreviews) > 4 {
		return errors.New("创作参数无效，最多支持 4 张图片")
	}
	for _, preview := range req.ImagePreviews {
		encoded, ok := strings.CutPrefix(preview, "data:image/jpeg;base64,")
		if !ok || len(encoded) > 400000 {
			return errors.New("图片预览格式或大小无效")
		}
		raw, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return errors.New("图片预览无法读取")
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(raw))
		if err != nil || cfg.Width > 1280 || cfg.Height > 1280 {
			return errors.New("图片预览尺寸或格式无效")
		}
	}
	return nil
}

// Keep images out of the text prompt, formatter and logs.
type previewKey struct{}

func userMessage(ctx context.Context, text string) any {
	previews, _ := ctx.Value(previewKey{}).([]string)
	if len(previews) == 0 {
		return text
	}
	parts := []map[string]any{{"type": "text", "text": text}}
	for _, url := range previews {
		parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]string{"url": url}})
	}
	return parts
}
