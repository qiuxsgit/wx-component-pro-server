package userapi

import (
	"net/http"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
)

func TestChangePhoneRequiresCurrentSessionProof(t *testing.T) {
	f := newFixture(t)
	first, second := f.loginSMS(t), f.loginSMS(t)
	const newCode = `{"new_phone":"13900000001","code":"123456"}`
	const sendNew = `{"new_phone":"13900000001","captcha_id":"challenge","captcha_value":"ABCD"}`
	for _, check := range []struct {
		method, path, payload string
	}{
		{http.MethodPost, "/auth/phone/sms-code", sendNew},
		{http.MethodPost, "/auth/phone/verify", `{"code":"123456"}`},
		{http.MethodPut, "/auth/phone", newCode},
	} {
		got, _ := f.request(t, check.method, check.path, check.payload, nil)
		if got.SubCode != httpx.SubNotLoggedIn {
			t.Fatalf("anonymous %s = %+v", check.path, got)
		}
	}
	got, _ := f.request(t, http.MethodPost, "/auth/phone/verify", `{"code":"wrong"}`, first)
	if got.SubCode != httpx.SubSMSCodeInvalid {
		t.Fatalf("wrong old code = %+v", got)
	}
	got, _ = f.request(t, http.MethodPost, "/auth/phone/verify", `{"code":"123456"}`, first)
	if got.Code != http.StatusOK {
		t.Fatalf("verify old phone = %+v", got)
	}
	got, _ = f.request(t, http.MethodPost, "/auth/phone/sms-code", sendNew, second)
	if got.SubCode != 40009 {
		t.Fatalf("new code without proof in this session = %+v", got)
	}
	got, _ = f.request(t, http.MethodPut, "/auth/phone", newCode, second)
	if got.SubCode != 40009 {
		t.Fatalf("change without proof in this session = %+v", got)
	}
	got, _ = f.request(t, http.MethodPost, "/auth/phone/sms-code", sendNew, first)
	if got.Code != http.StatusOK || !strings.HasPrefix(f.codes.sent, "change_phone_new:") {
		t.Fatalf("send new code = %+v, scene %q", got, f.codes.sent)
	}
	got, _ = f.request(t, http.MethodPut, "/auth/phone", `{"new_phone":"13900000001","code":"wrong"}`, first)
	if got.SubCode != httpx.SubSMSCodeInvalid {
		t.Fatalf("wrong new code = %+v", got)
	}
	f.sessionCache.fail = true
	got, cookies := f.request(t, http.MethodPut, "/auth/phone", newCode, first)
	if got.Code != http.StatusOK || f.codes.sent != f.codes.verified || len(cookies) == 0 || cookies[len(cookies)-1].MaxAge >= 0 {
		t.Fatalf("change phone = %+v, scene %q, cookies %v", got, f.codes.verified, cookies)
	}
	for _, stale := range []*http.Cookie{first, second} {
		got, _ = f.request(t, http.MethodGet, "/auth/me", "", stale)
		if got.SubCode != httpx.SubNotLoggedIn {
			t.Fatalf("old session survived = %+v", got)
		}
	}
	got, _ = f.request(t, http.MethodPost, "/auth/login/sms", `{"phone":"13900000001","code":"123456"}`, nil)
	if got.Code != http.StatusOK || !strings.Contains(string(got.Data), `"account_id":"9007199254740993"`) {
		t.Fatalf("new phone must keep the account ID: %+v", got)
	}
}
