package platformsetting

import (
	"context"
	"net"
	"net/netip"
	"net/url"
	"strings"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/publicnetwork"
)

const ToAPIsCallbackPath = "/callback/toapis"

type netIPResolver interface {
	LookupNetIP(context.Context, string, string) ([]netip.Addr, error)
}

func normalizePlatformBaseURL(ctx context.Context, value string, resolver netIPResolver) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	value = strings.TrimRight(value, "/")
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(u.Hostname(), "*") {
		return "", ErrInvalid
	}
	if u.Port() != "" && strings.Contains(u.Host, ":") && strings.HasSuffix(u.Host, ":") {
		return "", ErrInvalid
	}
	host := strings.ToLower(u.Hostname())
	if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
		if !isPublicPlatformIP(ip) {
			return "", ErrInvalid
		}
	} else {
		ips, lookupErr := resolver.LookupNetIP(ctx, "ip", host)
		if lookupErr != nil || len(ips) == 0 {
			return "", ErrInvalid
		}
		for _, ip := range ips {
			if !isPublicPlatformIP(ip) {
				return "", ErrInvalid
			}
		}
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host), nil
}

func isPublicPlatformIP(ip netip.Addr) bool {
	return publicnetwork.IsPublicIP(ip)
}

func ToAPIsCallbackURL(origin string, webhookConfigured bool) string {
	if !webhookConfigured {
		return ""
	}
	canonical, err := normalizeCallbackOrigin(origin)
	if err != nil || canonical == "" {
		return ""
	}
	return canonical + ToAPIsCallbackPath
}

func normalizeCallbackOrigin(origin string) (string, error) {
	origin = strings.TrimSpace(origin)
	if origin == "" {
		return "", nil
	}
	trimmed := strings.TrimRight(origin, "/")
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawPath != "" ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(u.Hostname(), "*") {
		return "", ErrInvalid
	}
	if u.Port() != "" && strings.Contains(u.Host, ":") && strings.HasSuffix(u.Host, ":") {
		return "", ErrInvalid
	}
	return "https://" + strings.ToLower(u.Host), nil
}

var defaultPlatformOriginResolver netIPResolver = net.DefaultResolver
