package config

import (
	"errors"
	"os"
	"strings"
)

type TenantAuthConfig struct {
	RedirectHosts   []string
	CaptchaProvider string
	SMS             AliyunSMSConfig
}

type AliyunSMSConfig struct {
	AccessKeyID     string
	AccessKeySecret string
	SignName        string
	TemplateCode    string
}

// Enabled reports whether the validated configuration enables real SMS.
func (c AliyunSMSConfig) Enabled() bool {
	return c.AccessKeyID != ""
}

// LoadTenantAuth reads tenant API configuration after Load has loaded the environment.
func LoadTenantAuth() (TenantAuthConfig, error) {
	c := TenantAuthConfig{
		CaptchaProvider: env("CAPTCHA_PROVIDER", "image"),
		SMS: AliyunSMSConfig{
			AccessKeyID:     strings.TrimSpace(os.Getenv("ALIYUN_SMS_ACCESS_KEY_ID")),
			AccessKeySecret: strings.TrimSpace(os.Getenv("ALIYUN_SMS_ACCESS_KEY_SECRET")),
			SignName:        strings.TrimSpace(os.Getenv("ALIYUN_SMS_SIGN_NAME")),
			TemplateCode:    strings.TrimSpace(os.Getenv("ALIYUN_SMS_TEMPLATE_CODE")),
		},
	}
	for host := range strings.SplitSeq(os.Getenv("USER_AUTH_REDIRECT_HOSTS"), ",") {
		if host = strings.TrimSpace(host); host != "" {
			c.RedirectHosts = append(c.RedirectHosts, host)
		}
	}
	if c.CaptchaProvider != "image" {
		return TenantAuthConfig{}, errors.New("CAPTCHA_PROVIDER 当前仅支持 image")
	}

	configured := 0
	for _, value := range []string{c.SMS.AccessKeyID, c.SMS.AccessKeySecret, c.SMS.SignName, c.SMS.TemplateCode} {
		if value != "" {
			configured++
		}
	}
	if configured != 0 && configured != 4 {
		return TenantAuthConfig{}, errors.New("ALIYUN_SMS_ACCESS_KEY_ID、ALIYUN_SMS_ACCESS_KEY_SECRET、ALIYUN_SMS_SIGN_NAME 与 ALIYUN_SMS_TEMPLATE_CODE 须同时配置")
	}
	return c, nil
}
