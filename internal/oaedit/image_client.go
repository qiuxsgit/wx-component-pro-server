package oaedit

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	_ "image/jpeg" // Decode sizes reported by actual JPEG content.
	_ "image/png"  // Decode sizes reported by actual PNG content.
	"io"
	"net/http"
	"strconv"
	"strings"
)

var ErrImageGeneration = errors.New("图片生成失败，请稍后重试")

type GeneratedImage struct {
	Bytes       []byte
	Usage       *ImageUsage
	RequestID   string
	ServiceTier string
}

const maxImageResponse = 15 << 20

func GenerateImage(ctx context.Context, model SelectedImageModel, prompt string) (GeneratedImage, error) {
	return generateImage(ctx, model.Endpoint, model.Key, model.Model, model.HTTPClient, model.Spec, model.Meter, prompt)
}

func generateImage(ctx context.Context, endpoint, key, model string, transport *http.Client, spec ImageSpec, meter PriceMeter, prompt string) (result GeneratedImage, err error) {
	if !spec.Valid() || meter != ImageCount && meter != ImageToken {
		return result, ErrImageGeneration
	}
	input := map[string]any{
		"model": model, "prompt": prompt, "size": strconv.Itoa(spec.Width) + "x" + strconv.Itoa(spec.Height),
	}
	if strings.HasPrefix(strings.ToLower(model), "doubao-seedream") {
		input["response_format"] = "b64_json"
		input["sequential_image_generation"] = "disabled"
		input["watermark"] = false
	} else {
		input["n"] = 1
		input["output_format"] = "png"
		if spec.Quality != "" {
			input["quality"] = spec.Quality
		}
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return result, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return result, ErrImageGeneration
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	if transport == nil {
		transport = http.DefaultClient
	}
	client := *transport
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	access := beginExchange(req, raw)
	defer func() { access.finish(ctx, key, result.RequestID, err) }()
	resp, err := access.do(&client, req)
	if err != nil {
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		return result, ErrImageGeneration
	}
	defer resp.Body.Close() //nolint:errcheck // read-only response
	result.RequestID = resp.Header.Get("X-Request-Id")
	if result.RequestID == "" {
		result.RequestID = resp.Header.Get("X-Tt-Logid")
	}
	result.ServiceTier = resp.Header.Get("X-Service-Tier")
	var reply struct {
		Data []struct {
			Base64 string `json:"b64_json"`
		} `json:"data"`
		Usage *imageProviderUsage `json:"usage"`
	}
	if resp.StatusCode != http.StatusOK {
		access.readRejection(resp)
		return result, ErrImageGeneration
	}
	if json.NewDecoder(io.LimitReader(resp.Body, maxImageResponse)).Decode(&reply) != nil ||
		len(reply.Data) != 1 || reply.Data[0].Base64 == "" {
		return result, ErrImageGeneration
	}
	data, err := base64.StdEncoding.DecodeString(reply.Data[0].Base64)
	if err != nil {
		return result, ErrImageGeneration
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || format != "png" && format != "jpeg" {
		return result, ErrImageGeneration
	}
	result.Bytes = data
	result.Usage = reply.Usage.meterUsage(meter, ImageSpec{Width: cfg.Width, Height: cfg.Height, Quality: spec.Quality})
	return result, nil
}

type imageTokenDetails struct {
	TextTokens  int64 `json:"text_tokens"`
	ImageTokens int64 `json:"image_tokens"`
}

type imageProviderUsage struct {
	GeneratedImages *int64             `json:"generated_images"`
	InputImages     int64              `json:"input_images"`
	InputTokens     *int64             `json:"input_tokens"`
	OutputTokens    *int64             `json:"output_tokens"`
	InputDetails    *imageTokenDetails `json:"input_tokens_details"`
	OutputDetails   *imageTokenDetails `json:"output_tokens_details"`
}

func (u *imageProviderUsage) meterUsage(meter PriceMeter, actual ImageSpec) *ImageUsage {
	if u == nil {
		return nil
	}
	result := ImageUsage{OutputImages: 1, OutputSizes: []ImageSpec{actual}}
	if meter == ImageCount {
		if u.GeneratedImages == nil || *u.GeneratedImages != 1 || u.InputImages != 0 {
			return nil
		}
		return &result
	}
	if u.InputDetails == nil || u.InputTokens == nil || u.OutputTokens == nil ||
		u.InputDetails.TextTokens < 0 || u.InputDetails.ImageTokens < 0 ||
		*u.InputTokens != u.InputDetails.TextTokens+u.InputDetails.ImageTokens || *u.OutputTokens < 1 {
		return nil
	}
	result.TextInput, result.ImageInput = u.InputDetails.TextTokens, u.InputDetails.ImageTokens
	result.ImageOutput = *u.OutputTokens
	if u.OutputDetails != nil {
		if u.OutputDetails.TextTokens < 0 || u.OutputDetails.ImageTokens < 1 ||
			u.OutputDetails.TextTokens+u.OutputDetails.ImageTokens != *u.OutputTokens {
			return nil
		}
		result.TextOutput, result.ImageOutput = u.OutputDetails.TextTokens, u.OutputDetails.ImageTokens
	}
	return &result
}
