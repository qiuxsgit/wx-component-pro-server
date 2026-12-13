package toapiswebhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWebhookVerifiesRawBodyBeforeAcceptance(t *testing.T) {
	now := time.Unix(1800000000, 0)
	for _, tc := range []struct {
		name   string
		delta  int64
		tamper bool
		want   int
	}{
		{"valid previous signature", 0, false, http.StatusNoContent},
		{"stale", -301, false, http.StatusUnauthorized},
		{"tampered", 0, true, http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			h := New(Deps{Now: func() time.Time { return now }, Keys: func(context.Context, string) ([]SigningKey, error) {
				return []SigningKey{{ProviderID: 7, Secret: "current"}, {ProviderID: 7, Secret: "previous"}}, nil
			}, Accept: func(_ context.Context, provider int64, event Event) error {
				calls++
				if provider != 7 || event.Task.ID != "tsk_123" || event.Task.State != "completed" {
					t.Fatalf("unexpected receipt: %d %+v", provider, event)
				}
				return nil
			}})
			body := `{ "id":"evt_1", "type":"generation.completed", "api_version":"v1", "data":{"task_id":"tsk_123","task_type":"image","status":"SUCCESS","result":{"type":"image","data":[{"url":"https://example.com/a.png"}]}}}`
			stamp := fmt.Sprint(now.Unix() + tc.delta)
			mac := hmac.New(sha256.New, []byte("previous"))
			_, _ = fmt.Fprint(mac, "evt_1."+stamp+"."+body)
			if tc.tamper {
				body += " "
			}
			r := httptest.NewRequest(http.MethodPost, "/callback/toapis", strings.NewReader(body))
			r.Header.Set("X-ToAPIs-Webhook-Id", "evt_1")
			r.Header.Set("X-ToAPIs-Webhook-Timestamp", stamp)
			r.Header.Set("X-ToAPIs-Webhook-Signature", fmt.Sprintf("v1=bad,v1=%x", mac.Sum(nil)))
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.want || (calls == 1) != (tc.want == http.StatusNoContent) {
				t.Fatalf("status=%d calls=%d", w.Code, calls)
			}
		})
	}
}
