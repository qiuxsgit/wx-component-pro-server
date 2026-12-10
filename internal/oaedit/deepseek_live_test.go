package oaedit

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"
)

var deepSeekLive = flag.Bool("deepseek-live", false, "enable the live DeepSeek SSE test using TEST_DEEPSEEK_API_KEY")
var deepSeekDialIP = flag.String("deepseek-dial-ip", "", "dial an official DeepSeek IP while keeping api.deepseek.com as the TLS hostname")

func TestDeepSeekLiveCancellation(t *testing.T) {
	if !*deepSeekLive {
		t.Skip("enable with -args -deepseek-live")
	}
	key := strings.TrimSpace(os.Getenv("TEST_DEEPSEEK_API_KEY"))
	if key == "" {
		t.Fatal("TEST_DEEPSEEK_API_KEY is not set")
	}
	client := newPublicModelClient()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if *deepSeekDialIP != "" {
		ip, err := netip.ParseAddr(*deepSeekDialIP)
		if err != nil {
			t.Fatal("invalid -deepseek-dial-ip")
		}
		transport := client.Transport.(*http.Transport)
		dial := transport.DialContext
		transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
			return dial(ctx, network, net.JoinHostPort(ip.String(), "443"))
		}
	}
	t.Cleanup(client.CloseIdleConnections)

	baseline := observeDeepSeekStream(t, client, key, false)
	if baseline.usage == nil || baseline.donePhase == "" || baseline.finishReason == "" {
		t.Fatal("the baseline did not return a finish reason, valid usage, and [DONE]")
	}
	interrupted := observeDeepSeekStream(t, client, key, true)
	if !interrupted.canceled {
		t.Fatal("no text arrived to trigger cancellation")
	}
}

type deepSeekStreamObservation struct {
	canceled     bool
	finishReason string
	finishPhase  string
	usage        *TokenUsage
	usagePhase   string
	donePhase    string
}

func observeDeepSeekStream(t *testing.T, client *http.Client, key string, cancelOnText bool) deepSeekStreamObservation {
	t.Helper()
	const endpoint = "https://api.deepseek.com/chat/completions"
	const payload = `{
		"model":"deepseek-flash",
		"thinking":{"type":"disabled"},
		"messages":[{"role":"user","content":"List every integer from 1 to 200 in order, each on a separate line. Output only the list."}],
		"stream":true,
		"stream_options":{"include_usage":true},
		"max_tokens":256
	}`
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close() //nolint:errcheck // Read-only upstream response.
	if res.StatusCode != http.StatusOK {
		t.Fatalf("DeepSeek returned %s", res.Status)
	}

	var observed deepSeekStreamObservation
	var readErr error
	requestID := res.Header.Get("X-Request-Id")
	reader := bufio.NewReader(res.Body)
	consumed, bufferedUntil := 0, 0
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			readErr = err
			break
		}
		consumed += len(line)
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		phase := "before_cancel"
		if observed.canceled {
			phase = "read_after_cancel"
			if consumed <= bufferedUntil {
				phase = "already_buffered"
			}
		}
		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			observed.donePhase = phase
			break
		}
		var event struct {
			ID      string          `json:"id"`
			Usage   json.RawMessage `json:"usage"`
			Choices []struct {
				FinishReason string `json:"finish_reason"`
				Delta        struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			t.Fatalf("invalid DeepSeek SSE event: %v", err)
		}
		if requestID == "" {
			requestID = event.ID
		}
		if event.Usage != nil && string(event.Usage) != "null" {
			observed.usage = decodeUsage(event.Usage)
			observed.usagePhase = phase
		}
		if len(event.Choices) == 0 {
			continue
		}
		choice := event.Choices[0]
		if choice.FinishReason != "" {
			observed.finishReason = choice.FinishReason
			observed.finishPhase = phase
		}
		if cancelOnText && !observed.canceled && choice.Delta.Content != "" {
			bufferedUntil = consumed + reader.Buffered()
			observed.canceled = true
			cancel()
		}
	}
	t.Logf("protocol=%s request_id=%q canceled=%t finish_reason=%q finish_phase=%q usage=%+v usage_phase=%q done_phase=%q read_error=%v",
		res.Proto, requestID, observed.canceled, observed.finishReason, observed.finishPhase,
		observed.usage, observed.usagePhase, observed.donePhase, readErr)
	if errors.Is(readErr, context.DeadlineExceeded) {
		t.Fatalf("timed out reading DeepSeek SSE: %v", readErr)
	}
	return observed
}
