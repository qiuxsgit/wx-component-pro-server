package platformsetting

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/net/publicsuffix"
)

const (
	KeyPublicOrigins     = "user_auth_public_origins"
	KeyOAAuthOrigin      = "oa_auth_origin"
	KeyConsoleOrigin     = "console_origin"
	KeyOAConsoleOrigin   = "oa_console_origin"
	KeyRedirectHosts     = "user_auth_redirect_hosts"
	KeyProjectMCPOrigin  = "project_mcp_origin"
	KeyIntegrationOrigin = "integration_origin"
)

type ConsoleOrigins struct {
	Console string `json:"console_origin"`
	OA      string `json:"oa_console_origin"`
	Auth    string `json:"oa_auth_origin"`
}

var hostName = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)*$`)

func normalizeSiteOrigin(raw string, auth bool) (string, error) {
	origin, err := NormalizeConsoleURL(raw)
	if err != nil || origin == "" {
		return origin, err
	}
	u, err := url.Parse(origin)
	if err != nil || !hostName.MatchString(u.Hostname()) || strings.HasSuffix(u.Host, ":") || (auth && (u.Scheme != "https" || !strings.Contains(u.Hostname(), "."))) {
		return "", ErrInvalid
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return "", ErrInvalid
		}
		if (port == "443" && u.Scheme == "https") || (port == "80" && u.Scheme == "http") {
			origin = u.Scheme + "://" + u.Hostname()
		}
	}
	return origin, nil
}

func normalizePublicOrigins(value string) (string, error) {
	var origins []string
	for part := range strings.SplitSeq(value, ",") {
		origin, err := normalizeSiteOrigin(part, false)
		if err != nil {
			return "", fmt.Errorf("%w: 请填写逗号分隔的官网根地址", ErrInvalid)
		}
		if origin != "" && !slices.Contains(origins, origin) {
			origins = append(origins, origin)
		}
	}
	return strings.Join(origins, ","), nil
}

func (r *Repository) PublicOrigins(ctx context.Context) ([]string, error) {
	var raw string
	err := r.db.QueryRowContext(ctx, "SELECT config_value FROM system_config WHERE config_key=?", KeyPublicOrigins).Scan(&raw)
	if err != nil || raw == "" {
		return nil, err
	}
	return strings.Split(raw, ","), nil
}

const originsQuery = `SELECT c.config_value,o.config_value,a.config_value FROM system_config c
 JOIN system_config o ON o.config_key=? JOIN system_config a ON a.config_key=? WHERE c.config_key=?`

func normalizeHosts(value string) (string, error) {
	var hosts []string
	for host := range strings.SplitSeq(value, ",") {
		host = strings.ToLower(strings.TrimSpace(host))
		if host == "" {
			continue
		}
		if len(host) > 253 || !hostName.MatchString(host) {
			return "", fmt.Errorf("%w: 请填写逗号分隔的主机名，不含协议、端口或路径", ErrInvalid)
		}
		if !slices.Contains(hosts, host) {
			hosts = append(hosts, host)
		}
	}
	return strings.Join(hosts, ","), nil
}

func consoleSite(origin string) string {
	host := strings.TrimPrefix(origin, "https://")
	if host == origin || len(host) > 253 || !hostName.MatchString(host) {
		return ""
	}
	site, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil {
		return ""
	}
	return site
}

// ValidForOA checks both workspace origins without requiring H5 authorization to be enabled.
func (o ConsoleOrigins) ValidForOA() bool {
	site := consoleSite(o.Console)
	return site != "" && site == consoleSite(o.OA) && o.Console != o.OA && o.Auth != o.Console && o.Auth != o.OA
}

// 官网设置和系统设置都锁定这三个地址，避免并发写入冲突。
func validateConsoleChange(ctx context.Context, tx *sql.Tx, key, value string) error {
	var console, oa, auth string
	err := tx.QueryRowContext(ctx, originsQuery+" FOR UPDATE", KeyOAConsoleOrigin, KeyOAAuthOrigin, KeyConsoleOrigin).Scan(&console, &oa, &auth)
	if err != nil {
		return fmt.Errorf("读取工作台地址: %w", err)
	}
	switch key {
	case KeyConsoleOrigin:
		console = value
	case KeyOAConsoleOrigin:
		oa = value
	case KeyOAAuthOrigin:
		auth = value
	}
	if auth != "" && (auth == strings.TrimSuffix(console, ":443") || auth == oa) {
		return fmt.Errorf("%w: 公众号网页授权地址不能与工作台地址相同", ErrInvalid)
	}
	if oa != "" && !(ConsoleOrigins{Console: console, OA: oa, Auth: auth}).ValidForOA() {
		return fmt.Errorf("%w: 请先设置微信工作台地址，两站须使用同一主域下不同的 HTTPS 主机且不带端口", ErrInvalid)
	}
	return nil
}

const pairQuery = `SELECT c.config_value,s.config_value FROM system_config c JOIN system_config s ON s.config_key=? WHERE c.config_key=?`

func (r *Repository) ConsoleOrigins(ctx context.Context) (ConsoleOrigins, error) {
	var origins ConsoleOrigins
	err := r.db.QueryRowContext(ctx, originsQuery, KeyOAConsoleOrigin, KeyOAAuthOrigin, KeyConsoleOrigin).Scan(&origins.Console, &origins.OA, &origins.Auth)
	return origins, err
}

func (r *Repository) RedirectHosts(ctx context.Context) ([]string, error) {
	var console, hosts string
	if err := r.db.QueryRowContext(ctx, pairQuery, KeyRedirectHosts, KeyConsoleOrigin).Scan(&console, &hosts); err != nil {
		return nil, err
	}
	if hosts != "" {
		return strings.Split(hosts, ","), nil
	}
	u, err := url.Parse(console)
	if err != nil {
		return nil, err
	}
	if u.Hostname() == "" {
		return nil, nil
	}
	return []string{u.Hostname()}, nil
}

func (r *Repository) ProjectMCPOrigin(ctx context.Context) (string, error) {
	var console, origin string
	err := r.db.QueryRowContext(ctx, pairQuery, KeyProjectMCPOrigin, KeyConsoleOrigin).Scan(&console, &origin)
	if origin == "" {
		origin = console
	}
	return origin, err
}
