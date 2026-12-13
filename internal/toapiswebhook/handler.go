package toapiswebhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

type SigningKey struct {
	ProviderID int64
	Secret     string
}
type Event struct {
	ID   string
	Test bool
	Task oaedit.ToAPIsImageTask
}
type Deps struct {
	Now    func() time.Time
	Keys   func(context.Context, string) ([]SigningKey, error)
	Accept func(context.Context, int64, Event) error
}

var externalID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

func New(d Deps) http.Handler {
	if d.Now == nil {
		d.Now = time.Now
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		id := r.Header.Get("X-ToAPIs-Webhook-Id")
		stamp := r.Header.Get("X-ToAPIs-Webhook-Timestamp")
		signatures := readSignatures(r.Header.Get("X-ToAPIs-Webhook-Signature"))
		seconds, err := strconv.ParseInt(stamp, 10, 64)
		now := d.Now().Unix()
		if err != nil || !externalID.MatchString(id) || seconds < now-300 || seconds > now+300 || len(signatures) == 0 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 256<<10))
		if err != nil {
			var oversized *http.MaxBytesError
			if errors.As(err, &oversized) {
				w.WriteHeader(http.StatusRequestEntityTooLarge)
			} else {
				w.WriteHeader(http.StatusBadRequest)
			}
			return
		}
		event, ok := parseEvent(raw, id)
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		keys, err := d.Keys(r.Context(), event.Task.ID)
		if err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		provider := verifiedProvider(keys, id+"."+stamp+".", signatures, raw)
		if provider == 0 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if err := d.Accept(r.Context(), provider, event); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func readSignatures(header string) [][]byte {
	if len(header) > 1024 {
		return nil
	}
	var signatures [][]byte
	for _, part := range strings.Split(header, ",") {
		value, ok := strings.CutPrefix(strings.TrimSpace(part), "v1=")
		if !ok || len(value) != sha256.Size*2 {
			continue
		}
		if signature, err := hex.DecodeString(value); err == nil {
			signatures = append(signatures, signature)
		}
	}
	return signatures
}

func verifiedProvider(keys []SigningKey, prefix string, signatures [][]byte, raw []byte) int64 {
	var provider int64
	for _, key := range keys {
		if key.Secret == "" || key.ProviderID == 0 {
			continue
		}
		mac := hmac.New(sha256.New, []byte(key.Secret))
		_, _ = io.WriteString(mac, prefix) // Hash writes cannot fail.
		_, _ = mac.Write(raw)
		expected := mac.Sum(nil)
		for _, sig := range signatures {
			if !hmac.Equal(expected, sig) {
				continue
			}
			if provider != 0 && provider != key.ProviderID {
				return 0
			}
			provider = key.ProviderID
		}
	}
	return provider
}

func parseEvent(raw []byte, id string) (Event, bool) {
	var wire struct {
		ID, Type string
		Version  string `json:"api_version"`
		Data     struct {
			ID          string `json:"task_id"`
			Type        string `json:"task_type"`
			Status      string
			FinishedAt  int64 `json:"finished_at"`
			CompletedAt int64 `json:"completed_at"`
			ExpiresAt   int64 `json:"expires_at"`
			Billing     struct {
				Status, Credits string
				CostUSD         string `json:"cost_usd"`
			}
			Usage  json.RawMessage
			Result struct {
				Type string
				Data []struct{ URL string }
			}
		}
	}
	if json.Unmarshal(raw, &wire) != nil || wire.ID != id || wire.Version != "v1" {
		return Event{}, false
	}
	if wire.Type == "endpoint.test" {
		return Event{ID: id, Test: true}, true
	}
	d := wire.Data
	if d.Type != "image" || !externalID.MatchString(d.ID) {
		return Event{}, false
	}
	task := oaedit.ToAPIsImageTask{ID: d.ID, FinishedAt: d.FinishedAt, CompletedAt: d.CompletedAt, ExpiresAt: d.ExpiresAt,
		BillingStatus: d.Billing.Status, Credits: d.Billing.Credits, CostUSD: d.Billing.CostUSD, Usage: d.Usage}
	switch {
	case wire.Type == "generation.completed" && d.Status == "SUCCESS" && d.Result.Type == "image" && len(d.Result.Data) == 1 && d.Result.Data[0].URL != "" && len(d.Result.Data[0].URL) <= 2048:
		task.State, task.ResultURL = "completed", d.Result.Data[0].URL
	case wire.Type == "generation.failed" && d.Status == "FAILURE":
		task.State = "failed"
	default:
		return Event{}, false
	}
	return Event{ID: id, Task: task}, true
}
