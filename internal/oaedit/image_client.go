package oaedit

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"net/url"
	"strconv"
)

var (
	ErrImageGeneration = errors.New("图片生成失败，请稍后重试")
	ErrImageDownload   = errors.New("图片结果下载失败")
)

type GeneratedImage struct {
	Bytes       []byte
	Usage       *ImageUsage
	RequestID   string
	ServiceTier string
}

const (
	maxImageResponse = 15 << 20
	maxImageSize     = 10 << 20
	maxImagePixels   = 40_000_000
)

func GenerateImage(ctx context.Context, model SelectedImageModel, prompt string) (GeneratedImage, error) {
	result, err := Generate(ctx, model, prompt)
	return result.GeneratedImage, err
}

func generateImage(ctx context.Context, m SelectedImageModel, prompt string) (result ImageResult, err error) {
	spec := m.Spec
	input := map[string]any{
		"model": m.Model, "prompt": prompt, "size": strconv.Itoa(spec.Width) + "x" + strconv.Itoa(spec.Height),
	}
	if m.Adapter == "seedream" {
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
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.Endpoint, bytes.NewReader(raw))
	if err != nil {
		return result, ErrImageGeneration
	}
	req.Header.Set("Authorization", "Bearer "+m.Key)
	req.Header.Set("Content-Type", "application/json")
	transport := m.HTTPClient
	if transport == nil {
		transport = http.DefaultClient
	}
	client := cloneNoRedirectClient(transport)
	access := beginExchange(req, raw)
	defer func() {
		if err != nil && !errors.Is(err, ErrImageRejected) {
			result.Review = true
		}
		access.finish(ctx, m.Key, result.RequestID, err)
	}()
	resp, err := access.do(client, req)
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
			URL    string `json:"url"`
		} `json:"data"`
		Usage json.RawMessage `json:"usage"`
	}
	if resp.StatusCode != http.StatusOK {
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if readErr == nil && rejectedImageSubmission(resp.StatusCode, body) {
			return result, ErrImageRejected
		}
		return result, ErrImageGeneration
	}
	if json.NewDecoder(io.LimitReader(resp.Body, maxImageResponse)).Decode(&reply) != nil || len(reply.Data) != 1 {
		return result, ErrImageGeneration
	}
	image := reply.Data[0]
	var actual ImageSpec
	switch {
	case image.Base64 != "" && image.URL == "":
		data, decodeErr := base64.StdEncoding.DecodeString(image.Base64)
		if decodeErr != nil {
			return result, ErrImageGeneration
		}
		result.Bytes, actual, err = validateImage(data)
	case image.URL != "" && image.Base64 == "":
		result.Bytes, actual, err = downloadImage(ctx, m.downloadClient, image.URL)
	default:
		return result, ErrImageGeneration
	}
	if err != nil {
		return result, ErrImageGeneration
	}
	actual.Quality = spec.Quality
	var usage imageProviderUsage
	if len(reply.Usage) > 0 && json.Unmarshal(reply.Usage, &usage) != nil ||
		usage.GeneratedImages != nil && *usage.GeneratedImages != 1 || usage.InputImages != 0 {
		result.Review = true
	}
	if m.Meter == ImageCount {
		result.Usage = singleImageUsage(actual)
		result.UsageReported = usage.GeneratedImages != nil && !result.Review
	} else if !result.Review {
		result.Usage = usage.tokenUsage(m.Adapter, actual)
		result.Review = result.Usage == nil
		result.UsageReported = !result.Review
	}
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

func (u imageProviderUsage) tokenUsage(adapter string, actual ImageSpec) *ImageUsage {
	result := singleImageUsage(actual)
	if u.InputTokens == nil || *u.InputTokens < 0 || u.OutputTokens == nil || *u.OutputTokens < 1 {
		return nil
	}
	if adapter == "seedream" && u.InputDetails == nil {
		u.InputDetails = &imageTokenDetails{TextTokens: *u.InputTokens}
	}
	if u.InputDetails == nil ||
		u.InputDetails.TextTokens < 0 || u.InputDetails.ImageTokens < 0 ||
		*u.InputTokens != u.InputDetails.TextTokens+u.InputDetails.ImageTokens {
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
	return result
}

func downloadImage(ctx context.Context, client *http.Client, resultURL string) ([]byte, ImageSpec, error) {
	if client == nil {
		client = newPublicModelClient()
	}
	client = cloneNoRedirectClient(client)
	parsed, err := url.Parse(resultURL)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || parsed.Fragment != "" {
		return nil, ImageSpec{}, ErrImageDownload
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return nil, ImageSpec{}, ErrImageDownload
	}
	response, err := client.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ImageSpec{}, ctx.Err()
		}
		return nil, ImageSpec{}, ErrImageDownload
	}
	defer response.Body.Close() //nolint:errcheck // response body is read-only.
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, ImageSpec{}, ErrImageDownload
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxImageSize+1))
	if err != nil {
		return nil, ImageSpec{}, ErrImageDownload
	}
	return validateImage(body)
}

func validateImage(body []byte) ([]byte, ImageSpec, error) {
	if len(body) > maxImageSize {
		return nil, ImageSpec{}, ErrImageDownload
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(body))
	if err != nil || (format != "png" && format != "jpeg") || config.Width <= 0 || config.Height <= 0 || config.Width > maxImagePixels/config.Height {
		return nil, ImageSpec{}, ErrImageDownload
	}
	if _, _, err := image.Decode(bytes.NewReader(body)); err != nil {
		return nil, ImageSpec{}, ErrImageDownload
	}
	return body, ImageSpec{Width: config.Width, Height: config.Height}, nil
}
