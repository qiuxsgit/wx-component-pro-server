package userapi

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

const exchangePath = "/api/v1/integration/authorizer-access-token"

func signedTokenRequest(key, secret, body, timestamp, nonce string) *http.Request {
	req := httptest.NewRequest("POST", exchangePath, strings.NewReader(body))
	req.Header.Set("X-Access-Key", key)
	req.Header.Set("X-Timestamp", timestamp)
	req.Header.Set("X-Nonce", nonce)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strings.Join([]string{"POST", exchangePath, key, timestamp, nonce, body}, "\n")))
	req.Header.Set("X-Signature", hex.EncodeToString(mac.Sum(nil)))
	return req
}

func TestTokenSignatureRequired(t *testing.T) {
	f := newFixture(t)
	const body = `{"appid":"wxkey1"}`
	const nonce = "000102030405060708090a0b0c0d0e0f"
	const key = "ak_test"
	const secret = "test-only"
	now := time.Now().Unix()
	for _, offset := range []int64{-601, 601} {
		req := signedTokenRequest(key, secret, body, strconv.FormatInt(now+offset, 10), nonce)
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, req)
		if !strings.Contains(w.Body.String(), `"code":401`) || !strings.Contains(w.Body.String(), "时间") {
			t.Fatalf("timestamp %d: %s", offset, w.Body.String())
		}
	}
	req := httptest.NewRequest("POST", exchangePath, strings.NewReader(body))
	req.SetBasicAuth(key, strings.Repeat("a", 43))
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)
	if !strings.Contains(w.Body.String(), `"code":401`) {
		t.Fatal("Basic authentication must be rejected")
	}
}

// 与 docs/integration.md 的 Python 示例共用的固定向量。
func TestAccessKeySignatureExample(t *testing.T) {
	req := signedTokenRequest("ak_example", "example-secret", `{"appid":"wx1"}`, "1700000000", "000102030405060708090a0b0c0d0e0f")
	if req.Header.Get("X-Signature") != "0c402e794592faf8da8bb16283b8c547d33fe3a38df190973787988921e2f323" {
		t.Fatal("signature differs from integration example")
	}
}
