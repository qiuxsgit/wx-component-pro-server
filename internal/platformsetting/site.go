package platformsetting

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/gfs"
)

type PublicSite struct {
	ProjectMCPOrigin string  `json:"project_mcp_origin,omitempty"`
	PublicURL        string  `json:"public_url,omitempty"`
	WechatName       string  `json:"wechat_name"`
	WechatGuide      string  `json:"wechat_guide"`
	WechatQRCodeURL  *string `json:"wechat_qrcode_url"`
	ConsoleURL       string  `json:"console_url"`
	PlatformName     string  `json:"platform_name"`
	IconURL          *string `json:"icon_url"`
}

type SiteSettings struct {
	PublicSite
	WechatQRCodeFileID string `json:"wechat_qrcode_file_id"`
	IconFileID         string `json:"icon_file_id"`
}

type SiteUpdate struct {
	WechatName         *string `json:"wechat_name"`
	WechatGuide        *string `json:"wechat_guide"`
	WechatQRCodeFileID *string `json:"wechat_qrcode_file_id"`
	WechatQRCodeOrigin string  `json:"-"`
	ConsoleURL         *string `json:"console_url"`
	PlatformName       *string `json:"platform_name"`
	IconFileID         *string `json:"icon_file_id"`
	IconOrigin         string  `json:"-"`
}

func (r *Repository) GFSConfig(ctx context.Context) (*gfs.Client, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT config_key, config_value FROM system_config WHERE config_key IN (?, ?, ?, ?)`,
		KeyGFSURL, KeyGFSAppID, KeyGFSAppSecret, KeyGFSPublicReadSecret)
	if err != nil {
		return nil, fmt.Errorf("read GFS settings: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor
	values := make(map[string]string, 4)
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, fmt.Errorf("scan GFS settings: %w", err)
		}
		values[key] = value
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read GFS settings rows: %w", err)
	}
	if values[KeyGFSURL] == "" || values[KeyGFSAppID] == "" || values[KeyGFSAppSecret] == "" || values[KeyGFSPublicReadSecret] == "" {
		return nil, gfs.ErrNotConfigured
	}
	url := values[KeyGFSURL]
	return gfs.New(gfs.Config{
		URL: url, AppID: values[KeyGFSAppID],
		AppSecret:        r.openGFSSecret(values[KeyGFSAppSecret], url),
		PublicReadSecret: r.openGFSSecret(values[KeyGFSPublicReadSecret], url),
	})
}

func (r *Repository) PublicSite(ctx context.Context) (PublicSite, error) {
	site, err := r.Site(ctx)
	return site.PublicSite, err
}

func (r *Repository) Site(ctx context.Context) (SiteSettings, error) {
	const q = `SELECT c.config_value, m.config_value, SUBSTRING_INDEX(u.config_value, ',', 1), COALESCE(s.config_value, ''), p.public_site_icon_file_id, p.public_site_icon_origin,
		p.wechat_name, p.wechat_guide, p.wechat_qrcode_file_id, p.wechat_qrcode_origin
		FROM platform_setting AS p JOIN system_config c ON c.config_key=? JOIN system_config m ON m.config_key=? JOIN system_config u ON u.config_key=? LEFT JOIN system_config AS s ON s.config_key = ? WHERE p.id = ?`
	var result SiteSettings
	var origin, qrOrigin string
	err := r.db.QueryRowContext(ctx, q, KeyConsoleOrigin, KeyProjectMCPOrigin, KeyPublicOrigins, KeyPlatformName, singletonID).Scan(&result.ConsoleURL, &result.ProjectMCPOrigin, &result.PublicURL, &result.PlatformName, &result.IconFileID, &origin,
		&result.WechatName, &result.WechatGuide, &result.WechatQRCodeFileID, &qrOrigin)
	if errors.Is(err, sql.ErrNoRows) {
		return SiteSettings{}, ErrMissingRow
	}
	if err != nil {
		return SiteSettings{}, fmt.Errorf("read public site settings: %w", err)
	}
	if result.IconFileID != "" || result.WechatQRCodeFileID != "" {
		client, configErr := r.GFSConfig(ctx)
		if configErr == nil {
			readURL := func(fileID, savedOrigin string) *string {
				id, err := strconv.ParseInt(fileID, 10, 64)
				if err != nil || id <= 0 || client.Origin() != savedOrigin {
					return nil
				}
				value := client.ReadURL(id)
				return &value
			}
			result.IconURL = readURL(result.IconFileID, origin)
			result.WechatQRCodeURL = readURL(result.WechatQRCodeFileID, qrOrigin)
		}
	}
	return result, nil
}

func (r *Repository) UpdateSite(ctx context.Context, change SiteUpdate) error {
	if change.WechatName != nil {
		value := strings.TrimSpace(*change.WechatName)
		if utf8.RuneCountInString(value) > 64 {
			return fmt.Errorf("%w: 公众号名称最多 64 个字符", ErrInvalid)
		}
		change.WechatName = &value
	}
	if change.WechatGuide != nil {
		value := strings.TrimSpace(*change.WechatGuide)
		if utf8.RuneCountInString(value) > 80 {
			return fmt.Errorf("%w: 关注引导语最多 80 个字符", ErrInvalid)
		}
		change.WechatGuide = &value
	}
	if change.ConsoleURL != nil {
		value, err := NormalizeConsoleURL(*change.ConsoleURL)
		if err != nil {
			return err
		}
		change.ConsoleURL = &value
	}
	if change.PlatformName != nil {
		value, err := NormalizePlatformName(*change.PlatformName)
		if err != nil {
			return err
		}
		change.PlatformName = &value
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin public site settings update: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no effect after commit
	if change.ConsoleURL != nil {
		if err := validateConsoleChange(ctx, tx, KeyConsoleOrigin, *change.ConsoleURL); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE system_config SET config_value=?,updated_at=NOW(6) WHERE config_key=?`, *change.ConsoleURL, KeyConsoleOrigin); err != nil {
			return err
		}
	}
	if change.IconFileID != nil || change.WechatName != nil || change.WechatGuide != nil || change.WechatQRCodeFileID != nil {
		var id int64
		if err := tx.QueryRowContext(ctx, `SELECT id FROM platform_setting WHERE id=? FOR UPDATE`, singletonID).Scan(&id); err != nil {
			return fmt.Errorf("lock public site settings: %w", err)
		}
		var origin, qrOrigin *string
		if change.WechatQRCodeFileID != nil {
			qrOrigin = &change.WechatQRCodeOrigin
		}
		if change.IconFileID != nil {
			origin = &change.IconOrigin
		}
		const q = `UPDATE platform_setting SET
			public_site_icon_file_id=COALESCE(?, public_site_icon_file_id), public_site_icon_origin=COALESCE(?, public_site_icon_origin),
			wechat_name=COALESCE(?, wechat_name), wechat_guide=COALESCE(?, wechat_guide),
			wechat_qrcode_file_id=COALESCE(?, wechat_qrcode_file_id), wechat_qrcode_origin=COALESCE(?, wechat_qrcode_origin),
			updated_at=NOW(6) WHERE id=?`
		if _, err := tx.ExecContext(ctx, q, change.IconFileID, origin,
			change.WechatName, change.WechatGuide, change.WechatQRCodeFileID, qrOrigin, id); err != nil {
			return fmt.Errorf("write public site settings: %w", err)
		}
	}
	if change.PlatformName != nil {
		var id int64
		if err := tx.QueryRowContext(ctx, `SELECT id FROM system_config WHERE config_key=? FOR UPDATE`, KeyPlatformName).Scan(&id); err != nil {
			return fmt.Errorf("lock platform name setting: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE system_config SET config_value=?, updated_at=NOW(6) WHERE id=?`, *change.PlatformName, id); err != nil {
			return fmt.Errorf("write platform name: %w", err)
		}
	}
	return tx.Commit()
}
