package oaedit

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

var (
	ErrImageRejected = errors.New("图片生成请求已被拒绝或已退款")
	ErrImagePending  = errors.New("暂时无法查询图片生成进度")
)

// A successful call with a task ID and no image is still pending.
type ImageResult struct {
	GeneratedImage
	TaskID        string
	CostUSD       string
	Credits       string
	UsageReported bool
	Refunded      bool
	Review        bool
}

type imageAdapter struct {
	generate func(context.Context, SelectedImageModel, string) (ImageResult, error)
	query    func(context.Context, SelectedImageModel, string) (ImageResult, error)
	tokens   bool
}

var imageAdapters = map[string]imageAdapter{
	"openai":   {generate: generateImage, tokens: true},
	"seedream": {generate: generateImage, tokens: true},
	"toapis":   {generate: submitToAPIs, query: queryToAPIs},
}

func knownImageAdapter(name string) bool { _, ok := imageAdapters[name]; return ok }

func (m SelectedImageModel) validImageConfig() bool {
	adapter, ok := imageAdapters[m.Adapter]
	return ok && m.Spec.Valid() && m.Spec.Quality != "auto" && m.Spec.Pixels() <= maxImagePixels &&
		(m.Meter == ImageCount || m.Meter == ImageToken && adapter.tokens)
}

func Generate(ctx context.Context, m SelectedImageModel, prompt string) (ImageResult, error) {
	if !m.validImageConfig() {
		return ImageResult{}, ErrImageRejected
	}
	return imageAdapters[m.Adapter].generate(ctx, m, prompt)
}

func Query(ctx context.Context, m SelectedImageModel, taskID string) (ImageResult, error) {
	adapter := imageAdapters[m.Adapter]
	if adapter.query == nil || taskID == "" {
		return ImageResult{Review: true}, ErrImageGeneration
	}
	return adapter.query(ctx, m, taskID)
}

func submitToAPIs(ctx context.Context, m SelectedImageModel, prompt string) (ImageResult, error) {
	client := NewToAPIsImageClient(m.BaseURL, m.Key, m.HTTPClient)
	task, err := client.Submit(ctx, ToAPIsImageRequest{Model: m.Model, Prompt: prompt})
	if errors.Is(err, ErrToAPIsSubmissionRejected) {
		return ImageResult{}, ErrImageRejected
	}
	if err != nil {
		return ImageResult{Review: true}, err
	}
	return m.toAPIsResult(ctx, task)
}

func queryToAPIs(ctx context.Context, m SelectedImageModel, taskID string) (ImageResult, error) {
	if m.Meter != ImageCount || !validToAPIsTaskID(taskID) {
		return ImageResult{Review: true}, ErrImageGeneration
	}
	task, err := NewToAPIsImageClient(m.BaseURL, m.Key, m.HTTPClient).Query(ctx, taskID)
	if err != nil {
		if errors.Is(err, ErrToAPIsTaskID) {
			return ImageResult{Review: true}, ErrImageGeneration
		}
		return ImageResult{TaskID: taskID}, ErrImagePending
	}
	return m.toAPIsResult(ctx, task)
}

func (m SelectedImageModel) toAPIsResult(ctx context.Context, task ToAPIsImageTask) (ImageResult, error) {
	out := ImageResult{TaskID: task.ID, CostUSD: task.CostUSD, Credits: task.Credits}
	out.RequestID = task.ID
	if task.Model != "" && task.Model != m.Model {
		out.Review = true
		return out, ErrImageGeneration
	}
	if task.BillingStatus == "refunded" {
		out.Refunded = true
		return out, ErrImageRejected
	}
	switch task.State {
	case "failed", "expired", "canceled", "cancelled":
		out.Review = true
		return out, ErrImageGeneration
	case "completed":
		data, spec, err := downloadImage(ctx, m.downloadClient, task.ResultURL)
		if err != nil {
			out.Review = true
			return out, err
		}
		spec.Quality = m.Spec.Quality
		out.Bytes = data
		out.Usage = singleImageUsage(spec)
		out.UsageReported, out.Review = imageBillingEvidence(task.Usage)
		out.Review = task.BillingStatus != "" && task.BillingStatus != "settled" || out.Review
	}
	return out, nil
}

func imageBillingEvidence(raw json.RawMessage) (reported, conflict bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return false, false
	}
	var usage struct {
		Type     string `json:"charge_type"`
		Requests *int   `json:"requests"`
		Results  *int   `json:"results"`
	}
	if json.Unmarshal(raw, &usage) != nil {
		return false, true
	}
	reported = usage.Results != nil && *usage.Results == 1 || usage.Requests != nil && *usage.Requests == 1
	return reported, usage.Type != "" && usage.Type != "per_request" && usage.Type != "per_image" ||
		usage.Requests != nil && *usage.Requests != 1 || usage.Results != nil && *usage.Results != 1
}

func singleImageUsage(spec ImageSpec) *ImageUsage {
	return &ImageUsage{OutputImages: 1, OutputSizes: []ImageSpec{spec}}
}

func rejectedImageSubmission(status int, body []byte) bool {
	switch status {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusPaymentRequired, http.StatusUnprocessableEntity, http.StatusTooManyRequests:
		var response struct {
			ID      string          `json:"id"`
			Billing json.RawMessage `json:"billing"`
			Usage   json.RawMessage `json:"usage"`
			Error   struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		return json.Unmarshal(body, &response) == nil && strings.TrimSpace(response.Error.Code) != "" &&
			response.ID == "" && response.Billing == nil && response.Usage == nil
	}
	return false
}
