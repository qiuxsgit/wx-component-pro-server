package oaedit

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/publicnetwork"
)

var ErrModelEndpoint = errors.New("请输入公网 HTTPS 模型接口地址，或沿用部署配置的模型网关")

func parseModelEndpoint(raw, trusted string) (*url.URL, bool, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, false, ErrModelEndpoint
	}
	legacy, err := url.Parse(trusted)
	if err == nil && legacy.Scheme == u.Scheme && strings.EqualFold(legacy.Hostname(), u.Hostname()) && legacy.Port() == u.Port() {
		return u, true, nil
	}
	if u.Scheme != "https" {
		return nil, false, ErrModelEndpoint
	}
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil && !publicnetwork.IsPublicIP(ip) {
		return nil, false, ErrModelEndpoint
	}
	return u, false, nil
}

func validateModelEndpoint(ctx context.Context, endpoint, trusted string) error {
	u, legacy, err := parseModelEndpoint(endpoint, trusted)
	if err != nil || legacy {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", u.Hostname())
	if err != nil || len(ips) == 0 {
		return ErrModelEndpoint
	}
	for _, ip := range ips {
		if !publicnetwork.IsPublicIP(ip) {
			return ErrModelEndpoint
		}
	}
	return nil
}

func newPublicModelClient() *http.Client {
	dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second, Control: publicnetwork.CheckSocket}
	return &http.Client{Transport: &http.Transport{
		DialContext:         dialer.DialContext,
		ForceAttemptHTTP2:   true,
		TLSHandshakeTimeout: 10 * time.Second,
		IdleConnTimeout:     90 * time.Second,
	}}
}
