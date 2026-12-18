package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
)

type TenantAuthConfig struct {
	RedirectHosts   []string
	PublicOrigins   []string
	CaptchaProvider string
	OAKey           string
	OASecret        string
}

// LoadTenantAuth reads tenant API configuration after Load has loaded the environment.
func LoadTenantAuth() (TenantAuthConfig, error) {
	c := TenantAuthConfig{
		CaptchaProvider: env("CAPTCHA_PROVIDER", "image"),
	}
	for host := range strings.SplitSeq(os.Getenv("USER_AUTH_REDIRECT_HOSTS"), ",") {
		if host = strings.TrimSpace(host); host != "" {
			c.RedirectHosts = append(c.RedirectHosts, host)
		}
	}
	for value := range strings.SplitSeq(os.Getenv("USER_AUTH_PUBLIC_ORIGINS"), ",") {
		origin := strings.TrimSpace(value)
		if origin == "" {
			continue
		}
		u, err := url.Parse(origin)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || origin != u.Scheme+"://"+u.Host {
			return TenantAuthConfig{}, fmt.Errorf("USER_AUTH_PUBLIC_ORIGINS 须填写完整 HTTP(S) 来源：%q", origin)
		}
		c.PublicOrigins = append(c.PublicOrigins, strings.ToLower(origin))
	}
	if c.CaptchaProvider != "image" {
		return TenantAuthConfig{}, errors.New("CAPTCHA_PROVIDER 当前仅支持 image")
	}

	c.OAKey, c.OASecret = os.Getenv("OA_INBOUND_ACCESS_KEY"), os.Getenv("OA_INBOUND_ACCESS_SECRET")
	if (c.OAKey != "" || c.OASecret != "") && (!regexp.MustCompile(`^ak_[A-Za-z0-9_-]{1,29}$`).MatchString(c.OAKey) || len(c.OASecret) < 32) {
		return TenantAuthConfig{}, errors.New("OA_INBOUND_ACCESS_KEY 与 OA_INBOUND_ACCESS_SECRET 须同时配置且格式有效")
	}
	return c, nil
}
