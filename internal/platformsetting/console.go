package platformsetting

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/net/publicsuffix"
)

const (
	KeyConsoleOrigin    = "console_origin"
	KeyOAConsoleOrigin  = "oa_console_origin"
	KeyRedirectHosts    = "user_auth_redirect_hosts"
	KeyProjectMCPOrigin = "project_mcp_origin"
)

type ConsoleOrigins struct {
	Console string `json:"console_origin"`
	OA      string `json:"oa_console_origin"`
}

var hostName = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)*$`)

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

// 对两种编辑入口锁定同一对地址，防止并发写入跨站组合。
func validateConsoleChange(ctx context.Context, tx *sql.Tx, key, value string) error {
	var console, oa string
	err := tx.QueryRowContext(ctx, pairQuery+" FOR UPDATE", KeyOAConsoleOrigin, KeyConsoleOrigin).Scan(&console, &oa)
	if err != nil {
		return fmt.Errorf("读取工作台地址: %w", err)
	}
	if key == KeyConsoleOrigin {
		console = value
	} else {
		oa = value
	}
	if oa != "" && (console == oa || consoleSite(console) == "" || consoleSite(console) != consoleSite(oa)) {
		return fmt.Errorf("%w: 请先设置微信工作台地址，两站须使用同一主域下不同的 HTTPS 主机且不带端口", ErrInvalid)
	}
	return nil
}

const pairQuery = `SELECT c.config_value,s.config_value FROM system_config c JOIN system_config s ON s.config_key=? WHERE c.config_key=?`

func (r *Repository) ConsoleOrigins(ctx context.Context) (ConsoleOrigins, error) {
	var origins ConsoleOrigins
	err := r.db.QueryRowContext(ctx, pairQuery, KeyOAConsoleOrigin, KeyConsoleOrigin).Scan(&origins.Console, &origins.OA)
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
