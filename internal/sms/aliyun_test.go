package sms

import (
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestAliyunSendSms(t *testing.T) {
	if teaSDKDebug {
		t.Skip("Tea SDK debug logging disables the Aliyun adapter")
	}
	const code = "987654"
	const keyID = "example-access-key-id"
	const keySecret = "example-access-key-secret"
	const signName = "示例签名"
	const template = "SMS_123456"
	for _, tt := range []struct {
		name   string
		status int
		body   string
		err    error
	}{
		{"accepted", http.StatusOK, `{"Code":"OK","Message":"OK","BizId":"example","RequestId":"example"}`, nil},
		{"rejected", http.StatusOK, `{"Code":"` + testPhone + `","Message":"` + code + `"}`, errSendFailed},
		{"malformed", http.StatusOK, `{}`, errDeliveryUnknown},
		{"provider error", http.StatusServiceUnavailable, `{"Code":"` + keyID + `","Message":"` + keySecret + `"}`, errDeliveryUnknown},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var requests atomic.Int32
			ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.TLS == nil || r.Method != http.MethodPost || r.Header.Get("x-acs-action") != "SendSms" {
					t.Error("expected an HTTPS SendSms POST")
				}
				q := r.URL.Query()
				if q.Get("PhoneNumbers") != testPhone || q.Get("SignName") != signName || q.Get("TemplateCode") != template || q.Get("TemplateParam") != `{"code":"`+code+`"}` {
					t.Error("unexpected SendSms parameters")
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tt.status)
				_, _ = fmt.Fprint(w, tt.body)
			}))
			defer ts.Close()

			sender, err := NewAliyun(keyID, keySecret, signName, template)
			if err != nil {
				t.Fatal(err)
			}
			client := sender.(*aliyunSender).client
			if *client.Endpoint != "dysmsapi.aliyuncs.com" || *client.Protocol != "https" {
				t.Fatal("unexpected production endpoint")
			}
			endpoint := strings.TrimPrefix(ts.URL, "https://")
			cert := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw}))
			client.Endpoint = &endpoint
			client.Ca = &cert

			err = sender.Send(t.Context(), testPhone, code)
			if !errors.Is(err, tt.err) {
				t.Fatal("expected a sanitized provider error")
			}
			if requests.Load() != 1 {
				t.Fatalf("provider got %d HTTP requests", requests.Load())
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if err := sender.Send(ctx, testPhone, code); !errors.Is(err, context.Canceled) || requests.Load() != 1 {
				t.Fatal("canceled context should skip the provider request")
			}
		})
	}
}

func TestNewAliyunRequiresConfigAndSafeSDKLogging(t *testing.T) {
	if _, err := NewAliyun("", "secret", "sign", "template"); err == nil {
		t.Fatal("incomplete configuration was accepted")
	}
	if teaSDKDebug {
		if _, err := NewAliyun("id", "secret", "sign", "template"); err == nil {
			t.Fatal("accepted configuration with SDK request logging enabled")
		}
	}
}
