package userapi

import (
	"context"
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"github.com/gin-gonic/gin"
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

type keyConfigProbe struct {
	AccessKeyStore
	saved *tenant.AccessKey
}

func (p *keyConfigProbe) KeyPoliciesEnabled(context.Context) (bool, error) { return false, nil }

func (p *keyConfigProbe) SaveAccessKey(_ context.Context, _ int64, k *tenant.AccessKey, _ string) error {
	p.saved = k
	return nil
}

func TestAccessKeyUnionIDOptIn(t *testing.T) {
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub := base64.StdEncoding.EncodeToString(key.PublicKey().Bytes())
	box, _ := secretbox.New(strings.Repeat("ab", 32))
	for _, tc := range []struct {
		id, extra string
		want      bool
	}{
		{"", "", false}, {"", `,"allow_unionid":true`, true}, {"7", `,"allow_unionid":true`, true}, {"7", `,"allow_unionid":false`, false},
	} {
		store := &keyConfigProbe{}
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Set("tenant.membership", &tenant.Membership{Tenant: tenant.Tenant{ID: 17}})
		c.Params = gin.Params{{Key: "id", Value: tc.id}}
		c.Request = httptest.NewRequest("POST", "/", strings.NewReader(`{"name":"test","appids":["wxA"],"client_public_key":"`+pub+`"`+tc.extra+`}`))
		c.Request.Header.Set("X-Workspace-Request", "1")
		New(Deps{AccessKeys: store, KeyBox: box}).saveAccessKey(c)
		if store.saved == nil || store.saved.AllowUnionID != tc.want {
			t.Fatal(tc)
		}
	}
}

type keyModeProbe struct {
	AccessKeyStore
	enabled bool
}

func (p *keyModeProbe) KeyPoliciesEnabled(context.Context) (bool, error) { return p.enabled, nil }
func (p *keyModeProbe) ListAccessKeys(context.Context, int64) ([]tenant.AccessKey, error) {
	p.enabled = true
	return []tenant.AccessKey{{ID: 1}}, nil
}
func (p *keyModeProbe) KeyCatalog(context.Context, tenant.KeyActor) (tenant.KeyCatalog, error) {
	return tenant.KeyCatalog{Keys: []tenant.PolicyKey{{ID: 1, Bindings: []tenant.KeyBinding{}}}}, nil
}

func TestAccessKeyListModeSwitch(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Set(userKey, &account.Account{ID: 1})
	c.Set("tenant.membership", &tenant.Membership{Tenant: tenant.Tenant{ID: 17}})
	c.Request = httptest.NewRequest("GET", "/", nil)
	New(Deps{AccessKeys: &keyModeProbe{}}).listAccessKeys(c)
	if !strings.Contains(w.Body.String(), `"policies_enabled":true`) || !strings.Contains(w.Body.String(), `"bindings":[]`) || strings.Contains(w.Body.String(), "allow_unionid") {
		t.Fatal("legacy response after switch")
	}
}
