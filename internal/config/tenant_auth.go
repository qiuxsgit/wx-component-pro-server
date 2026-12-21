package config

import (
	"errors"
	"net"
	"os"
	"regexp"
)

type TenantAuthConfig struct {
	CaptchaProvider string

	OAKey        string
	OASecret     string
	OAServiceURL string
}

// LoadTenantAuth reads tenant API configuration after Load has loaded the environment.
func LoadTenantAuth() (TenantAuthConfig, error) {
	c := TenantAuthConfig{
		CaptchaProvider: env("CAPTCHA_PROVIDER", "image"),
	}
	if c.CaptchaProvider != "image" {
		return TenantAuthConfig{}, errors.New("CAPTCHA_PROVIDER 当前仅支持 image")
	}

	c.OAServiceURL = os.Getenv("OA_SERVICE_URL")
	// K3s injects the same-namespace Service address into new pods.
	if c.OAServiceURL == "" {
		host, port := os.Getenv("WX_COMPONENT_PRO_OA_SERVER_SERVICE_HOST"), os.Getenv("WX_COMPONENT_PRO_OA_SERVER_SERVICE_PORT")
		if host != "" && port != "" {
			c.OAServiceURL = "http://" + net.JoinHostPort(host, port)
		}
	}
	c.OAKey, c.OASecret = os.Getenv("OA_INBOUND_ACCESS_KEY"), os.Getenv("OA_INBOUND_ACCESS_SECRET")
	if (c.OAKey != "" || c.OASecret != "") && (!regexp.MustCompile(`^ak_[A-Za-z0-9_-]{1,29}$`).MatchString(c.OAKey) || len(c.OASecret) < 32) {
		return TenantAuthConfig{}, errors.New("OA_INBOUND_ACCESS_KEY 与 OA_INBOUND_ACCESS_SECRET 须同时配置且格式有效")
	}
	return c, nil
}
