package adminapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
)

type phoneAuditWriter func(context.Context, oplog.Record) error

func (f phoneAuditWriter) Append(ctx context.Context, rec oplog.Record) error {
	return f(ctx, rec)
}

func TestWriteRevealedAccountPhone(t *testing.T) {
	const phone = "19958000001"
	customer := &account.Account{ID: 42, Phone: phone}
	actor := oplog.Actor{Type: oplog.ActorPlatform, ID: 17, Name: "operator"}
	for _, tc := range []struct {
		name       string
		writer     bool
		writeError error
		wantCode   int
		wantSub    int
	}{
		{name: "success", writer: true, wantCode: 200},
		{name: "append fails", writer: true, writeError: errors.New("audit unavailable"), wantCode: 500, wantSub: 50000},
		{name: "no writer", wantCode: 500, wantSub: 50000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(response)
			c.Request = httptest.NewRequest(http.MethodPost, "/accounts/42/phone", nil)
			c.Set(httpx.RequestIDKey, "reveal-test")
			calls := 0
			var writer oplog.Writer
			if tc.writer {
				writer = phoneAuditWriter(func(_ context.Context, record oplog.Record) error {
					calls++
					if c.Writer.Written() {
						t.Error("response started before writing the audit")
					}
					if record.Actor != actor || record.Action != "platform.account.phone.view" ||
						record.Result != oplog.ResultSuccess || record.RequestID != "reveal-test" ||
						record.Detail["account_id"] != "42" || record.CreatedAt.IsZero() {
						t.Errorf("unexpected audit: %+v", record)
					}
					encoded, err := json.Marshal(record)
					if err != nil || strings.Contains(string(encoded), phone) {
						t.Errorf("audit serialization error or raw phone in audit: %s; %v", encoded, err)
					}
					return tc.writeError
				})
			}
			api := New(Deps{Oplog: writer})
			api.writeRevealedAccountPhone(c, customer, actor)
			var envelope struct {
				Code    int
				SubCode int
				Data    struct{ Phone string }
			}
			if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || response.Code != 200 ||
				envelope.Code != tc.wantCode || envelope.SubCode != tc.wantSub {
				t.Fatalf("unexpected response: HTTP %d %s (%v)", response.Code, response.Body, err)
			}
			if (tc.writer && calls != 1) || (!tc.writer && calls != 0) {
				t.Errorf("unexpected audit writes: %d", calls)
			}
			if tc.wantCode == 200 {
				if envelope.Data.Phone != phone || response.Header().Get("Cache-Control") != "no-store" {
					t.Errorf("missing phone or cache policy: %s; %v", response.Body, response.Header())
				}
			} else if strings.Contains(response.Body.String(), phone) {
				t.Errorf("failed audit disclosed a phone: %s", response.Body)
			}
		})
	}
}
