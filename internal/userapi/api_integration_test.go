//go:build integration

package userapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/captcha"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/router"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/sms"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/userapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
)

func TestTenantSignupThroughRouter(t *testing.T) {
	redisAddr := os.Getenv("WXC_TEST_REDIS_ADDR")
	if redisAddr == "" {
		t.Skip("未设置 WXC_TEST_REDIS_ADDR")
	}
	db := testdb.Open(t)
	ctx := context.Background()
	mc := &signupCache{Cache: cache.NewRedis(redisAddr, "", 0)}
	if err := mc.Ping(ctx); err != nil {
		t.Fatal(err)
	}

	const (
		phone        = "19900200001"
		smsOnlyPhone = "19900200002"
		newPhone     = "19900200003"
	)
	t.Cleanup(func() {
		const owner = `(SELECT id FROM account WHERE phone IN (?, ?))`
		const own = `(SELECT id FROM tenant WHERE owner_account_id IN ` + owner + `)`
		testdb.Exec(t, db, `DELETE FROM tenant_role_permission WHERE tenant_id IN `+own, phone, newPhone)
		testdb.Exec(t, db, `DELETE FROM tenant_member WHERE tenant_id IN `+own, phone, newPhone)
		testdb.Exec(t, db, `DELETE FROM tenant WHERE owner_account_id IN `+owner, phone, newPhone)
		testdb.Exec(t, db, `DELETE FROM account WHERE phone IN (?, ?, ?)`, phone, smsOnlyPhone, newPhone)
		if err := mc.ReturnQuota(ctx, mc.counters); err != nil {
			t.Error(err)
		}
		for _, number := range []string{phone, smsOnlyPhone, newPhone} {
			if err := mc.Del(ctx, "wxcp:sms:cd:"+number); err != nil {
				t.Error(err)
			}
		}
	})
	ids := testdb.IDGen(t, db, "account", "tenant", "tenant_member", "tenant_role_permission")
	settings := platformsetting.NewRepository(db, nil)
	original, err := settings.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := settings.Update(ctx, *original); err != nil {
			t.Error(err)
		}
	})
	setQuota := func(key, value string) {
		t.Helper()
		var remark string
		if err := db.QueryRow("SELECT remark FROM system_config WHERE config_key=?", key).Scan(&remark); err != nil {
			t.Fatal(err)
		}
		if _, err := settings.UpdateSetting(ctx, key, &value, remark); err != nil {
			t.Fatal(err)
		}
	}
	codes := &captureSender{}
	logger := slog.New(slog.DiscardHandler)
	api := userapi.New(userapi.Deps{
		Accounts: account.NewRepository(db, ids),
		Tenants:  tenant.NewRepository(db, ids),
		Settings: settings, Cache: mc,
		Captcha:  captcha.NewImage(mc),
		Sessions: usersession.NewStore(mc),
		SMS:      sms.NewService(mc, codes, settings, logger),
	})
	r := router.New(router.Deps{User: api, Logger: logger})

	var cookie *http.Cookie
	request := func(method, path string, payload map[string]string, wantCode int, out any) []*http.Cookie {
		t.Helper()
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, "/api/v1"+path, bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var envelope struct {
			Code    int             `json:"code"`
			SubCode int             `json:"subCode"`
			Data    json.RawMessage `json:"data"`
		}
		wantStatus := wantCode
		if wantCode >= 1000 {
			wantStatus = wantCode / 100
		}
		if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil || w.Code != 200 ||
			envelope.Code != wantStatus || (wantCode >= 1000 && envelope.SubCode != wantCode) {
			t.Fatalf("%s %s = HTTP %d, %s", method, path, w.Code, w.Body.String())
		}
		if wantCode == http.StatusUnauthorized && envelope.SubCode != httpx.SubNotLoggedIn {
			t.Fatalf("%s %s subCode = %d", method, path, envelope.SubCode)
		}
		if out != nil {
			if err := json.Unmarshal(envelope.Data, out); err != nil {
				t.Fatal(err)
			}
		}
		return w.Result().Cookies()
	}
	requestCaptcha := func(path string, payload map[string]string, wantCode int) {
		t.Helper()
		var challenge captcha.Challenge
		request(http.MethodGet, "/auth/captcha", nil, http.StatusOK, &challenge)
		answer, found, err := mc.Get(ctx, "wxcp:captcha:"+challenge.CaptchaID)
		if err != nil || !found {
			t.Fatalf("未保存图形挑战: %v", err)
		}
		payload["captcha_id"], payload["captcha_value"] = challenge.CaptchaID, answer
		request(http.MethodPost, path, payload, wantCode, nil)
	}
	smsRequest := func(phone, scene string, wantCode int) {
		t.Helper()
		requestCaptcha("/auth/sms-code", map[string]string{"phone": phone, "scene": scene}, wantCode)
	}
	clearCooldown := func(number string) {
		t.Helper()
		if err := mc.Del(ctx, "wxcp:sms:cd:"+number); err != nil {
			t.Fatal(err)
		}
	}

	setQuota(platformsetting.KeySMSDailyLimit, "0")
	smsRequest(phone, sms.SceneRegister, httpx.SubSMSDailyQuotaExhausted)
	if codes.phone != "" {
		t.Fatal("额度为零仍调用了短信供应商")
	}
	setQuota(platformsetting.KeySMSDailyLimit, "500")
	smsRequest(phone, sms.SceneRegister, http.StatusOK)
	if codes.phone != phone || len(codes.code) != 6 {
		t.Fatalf("短信发送参数不正确")
	}
	request(http.MethodPost, "/auth/login/sms", map[string]string{"phone": phone, "code": codes.code}, http.StatusBadRequest, nil)
	payload := map[string]string{"phone": phone, "code": codes.code, "nickname": "测试账号", "password": "test-registration-123"}
	login := request(http.MethodPost, "/auth/register", payload, http.StatusOK, nil)
	if len(login) != 1 || login[0].Name != usersession.CookieName {
		t.Fatalf("登录 Cookie 未签发")
	}
	cookie = login[0]
	request(http.MethodPost, "/auth/register", payload, http.StatusBadRequest, nil)
	setQuota(platformsetting.KeyTenantQuotaDefault, "0")
	request(http.MethodPost, "/tenants", map[string]string{"name": "itest-p2-tenant"}, httpx.SubTenantQuotaExceeded, nil)
	setQuota(platformsetting.KeyTenantQuotaDefault, "1")
	request(http.MethodPost, "/tenants", map[string]string{"name": "itest-p2-tenant"}, http.StatusCreated, nil)
	var memberships []struct {
		ID   string `json:"tenant_id"`
		Role string `json:"role"`
	}
	request(http.MethodGet, "/tenants", nil, http.StatusOK, &memberships)
	if len(memberships) != 1 || memberships[0].ID == "" || memberships[0].Role != "owner" {
		t.Fatalf("租户列表 = %+v", memberships)
	}
	request(http.MethodPost, "/auth/logout", nil, http.StatusOK, nil)
	request(http.MethodGet, "/auth/me", nil, http.StatusUnauthorized, nil)

	cookie = nil
	smsRequest(smsOnlyPhone, sms.SceneLogin, http.StatusOK)
	login = request(http.MethodPost, "/auth/login/sms", map[string]string{"phone": smsOnlyPhone, "code": codes.code}, http.StatusOK, nil)
	if len(login) != 1 || login[0].Name != usersession.CookieName {
		t.Fatalf("首登会话未签发")
	}
	cookie = login[0]
	var smsAccount struct {
		ID          string `json:"account_id"`
		Phone       string `json:"phone"`
		HasPassword bool   `json:"has_password"`
	}
	request(http.MethodGet, "/auth/me", nil, http.StatusOK, &smsAccount)
	if smsAccount.ID == "" || smsAccount.Phone != smsOnlyPhone || smsAccount.HasPassword {
		t.Fatalf("短信首登账号 = %+v", smsAccount)
	}

	var originalAccount struct {
		ID string `json:"account_id"`
	}
	for attempt := 1; attempt <= 10; attempt++ {
		code := httpx.SubBadCredentials
		if attempt == 10 {
			code = httpx.SubPasswordLocked
		}
		request(http.MethodPost, "/auth/login/password", map[string]string{"phone": newPhone, "password": "wrong-password"}, code, nil)
	}
	passwordLogin := map[string]string{"phone": phone, "password": "test-registration-123"}
	cookie = request(http.MethodPost, "/auth/login/password", passwordLogin, http.StatusOK, &originalAccount)[0]
	secondSession := request(http.MethodPost, "/auth/login/password", passwordLogin, http.StatusOK, nil)[0]
	clearCooldown(phone)
	smsRequest(phone, sms.SceneLogin, http.StatusOK)
	oldLoginCode := codes.code
	smsRequest(newPhone, sms.SceneLogin, http.StatusOK)
	unboundLoginCode := codes.code
	request(http.MethodPost, "/auth/phone/verify", map[string]string{"code": oldLoginCode}, httpx.SubSMSCodeInvalid, nil)
	clearCooldown(phone)
	requestCaptcha("/auth/phone/sms-code", map[string]string{}, http.StatusOK)
	oldCode := map[string]string{"code": codes.code}
	request(http.MethodPost, "/auth/phone/verify", oldCode, http.StatusOK, nil)
	request(http.MethodPost, "/auth/phone/verify", oldCode, httpx.SubSMSCodeInvalid, nil)
	clearCooldown(smsOnlyPhone)
	requestCaptcha("/auth/phone/sms-code", map[string]string{"new_phone": smsOnlyPhone}, http.StatusOK)
	request(http.MethodPut, "/auth/phone", map[string]string{"new_phone": smsOnlyPhone, "code": codes.code}, httpx.SubPhoneAlreadyRegistered, nil)
	clearCooldown(newPhone)
	requestCaptcha("/auth/phone/sms-code", map[string]string{"new_phone": newPhone}, http.StatusOK)
	rotated := request(http.MethodPut, "/auth/phone", map[string]string{"new_phone": newPhone, "code": codes.code}, http.StatusOK, nil)
	if len(rotated) != 1 || rotated[0].Name != usersession.CookieName || rotated[0].MaxAge >= 0 {
		t.Fatalf("换号成功后没有清除当前 Cookie: %v", rotated)
	}
	request(http.MethodGet, "/auth/me", nil, http.StatusUnauthorized, nil)
	cookie = secondSession
	request(http.MethodGet, "/auth/me", nil, http.StatusUnauthorized, nil)
	cookie = nil
	request(http.MethodPost, "/auth/login/sms", map[string]string{"phone": phone, "code": oldLoginCode}, httpx.SubSMSCodeInvalid, nil)
	request(http.MethodPost, "/auth/login/sms", map[string]string{"phone": newPhone, "code": unboundLoginCode}, httpx.SubSMSCodeInvalid, nil)
	passwordLogin["phone"] = newPhone
	var changedAccount struct {
		ID string `json:"account_id"`
	}
	cookie = request(http.MethodPost, "/auth/login/password", passwordLogin, http.StatusOK, &changedAccount)[0]
	if changedAccount.ID != originalAccount.ID {
		t.Fatalf("换号后账号 ID 从 %q 变为 %q", originalAccount.ID, changedAccount.ID)
	}
	originalMembership := memberships[0]
	request(http.MethodGet, "/tenants", nil, http.StatusOK, &memberships)
	if len(memberships) != 1 || memberships[0] != originalMembership {
		t.Fatalf("换号后工作空间关系 = %+v，原关系 %+v", memberships, originalMembership)
	}
}

// 记录本轮实际增加的密码失败、验证码和短信计数，结束后按次数退回。
type signupCache struct {
	cache.Cache
	counters []string
}

func (c *signupCache) IncrWithTTL(ctx context.Context, key string, ttl time.Duration) (int64, error) {
	n, err := c.Cache.IncrWithTTL(ctx, key, ttl)
	if err == nil {
		c.counters = append(c.counters, key)
	}
	return n, err
}

func (c *signupCache) TakeQuota(ctx context.Context, quotas []cache.Quota) (int, error) {
	exceeded, err := c.Cache.TakeQuota(ctx, quotas)
	if err == nil && exceeded < 0 {
		for _, q := range quotas {
			c.counters = append(c.counters, q.Key)
		}
	}
	return exceeded, err
}

type captureSender struct {
	phone, code string
}

func (s *captureSender) Send(_ context.Context, phone, code string) error {
	s.phone, s.code = phone, code
	return nil
}
