package oaedit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
)

type Client struct {
	endpoint, key, model string
	http                 http.Client
}

func NewClient(endpoint, key, model string, httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	client := *httpClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{endpoint: endpoint, key: key, model: model, http: client}
}

func (c *Client) Stream(ctx context.Context, system, user string, emit func(ModelDelta) error) error {
	_, err := c.stream(ctx, system, user, UsageOptions{}, false, emit)
	return err
}

func (c *Client) StreamUsage(ctx context.Context, system, user string, options UsageOptions, emit func(ModelDelta) error) (UsageResult, error) {
	return c.stream(ctx, system, user, options, true, emit)
}

func (c *Client) stream(ctx context.Context, system, user string, options UsageOptions, trackUsage bool, emit func(ModelDelta) error) (result UsageResult, err error) {
	type message struct {
		Role    string `json:"role"`
		Content any    `json:"content"`
	}
	input := struct {
		Model         string          `json:"model"`
		Messages      []message       `json:"messages"`
		Stream        bool            `json:"stream"`
		MaxTokens     int             `json:"max_tokens,omitempty"`
		StreamOptions map[string]bool `json:"stream_options,omitempty"`
		ServiceTier   string          `json:"service_tier,omitempty"`
	}{MaxTokens: options.MaxTokens, Model: c.model, Messages: []message{{"system", system}, {"user", userMessage(ctx, user)}}, Stream: true, ServiceTier: options.ServiceTier}
	if options.IncludeUsage {
		input.StreamOptions = map[string]bool{"include_usage": true}
	}
	payload, err := json.Marshal(input)
	if err != nil {
		return result, err
	}
	var wroteHeaders atomic.Bool
	if trackUsage {
		ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
			WroteHeaders: func() { wroteHeaders.Store(true) },
		})
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return result, errors.New("invalid AI endpoint")
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if options.ClientRequestID != "" {
		req.Header.Set("X-Client-Request-Id", options.ClientRequestID)
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	access := beginExchange(req, payload)
	defer func() { access.finish(ctx, c.key, result.RequestID, err) }()
	res, err := access.do(&c.http, req)
	result.Started = err == nil || wroteHeaders.Load()
	if err != nil {
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		return result, errors.New("AI provider connection failed")
	}
	defer res.Body.Close() //nolint:errcheck // Read-only upstream response.
	result.RequestID = res.Header.Get("X-Request-Id")
	result.ServiceTier = res.Header.Get("X-Service-Tier")
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		access.readRejection(res)
		if ctx.Value(previewKey{}) != nil && (res.StatusCode == http.StatusBadRequest || res.StatusCode == http.StatusUnprocessableEntity) {
			return result, &StageError{Code: "image_rejected"}
		}
		return result, errors.New("AI provider rejected request")
	}

	scanner := bufio.NewScanner(res.Body)
	scanner.Buffer(make([]byte, 4096), 256<<10)
	for scanner.Scan() {
		data, ok := strings.CutPrefix(scanner.Text(), "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			return result, nil
		}
		var event struct {
			ID          json.RawMessage `json:"id"`
			Usage       json.RawMessage `json:"usage"`
			Error       json.RawMessage `json:"error"`
			ServiceTier string          `json:"service_tier"`
			Choices     []struct {
				Delta ModelDelta `json:"delta"`
			} `json:"choices"`
		}
		if json.Unmarshal([]byte(data), &event) != nil {
			return result, errors.New("invalid AI provider event")
		}
		if trackUsage {
			if event.ServiceTier != "" {
				result.ServiceTier = event.ServiceTier
			}
			if result.RequestID == "" {
				_ = json.Unmarshal(event.ID, &result.RequestID)
			}
			if usage := decodeUsage(event.Usage); usage != nil {
				result.Usage = usage
			}
		}
		if len(event.Error) != 0 && string(event.Error) != "null" {
			return result, errors.New("invalid AI provider event")
		}
		if len(event.Choices) > 0 && event.Choices[0].Delta != (ModelDelta{}) {
			if err := emit(event.Choices[0].Delta); err != nil {
				return result, err
			}
		}
	}
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	return result, errors.New("AI provider stream interrupted")
}
