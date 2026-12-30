package platformsetting

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type PublicSite struct {
	ShowAgencyAds     bool    `json:"show_agency_ads,omitempty"`
	ICPNumber         string  `json:"icp_number"`
	ICPURL            string  `json:"icp_url"`
	PoliceNumber      string  `json:"police_number"`
	PoliceURL         string  `json:"police_url"`
	PoliceIconURL     *string `json:"police_icon_url"`
	HasCases          bool    `json:"has_cases"`
	IntegrationOrigin string  `json:"integration_origin,omitempty"`
	ProjectMCPOrigin  string  `json:"project_mcp_origin,omitempty"`
	PublicURL         string  `json:"public_url,omitempty"`
	WechatName        string  `json:"wechat_name"`
	WechatGuide       string  `json:"wechat_guide"`
	WechatQRCodeURL   *string `json:"wechat_qrcode_url"`
	ConsoleURL        string  `json:"console_url"`
	PlatformName      string  `json:"platform_name"`
	IconURL           *string `json:"icon_url"`
}

type SiteSettings struct {
	PublicSite
	PoliceIconFileID   string `json:"police_icon_file_id"`
	WechatQRCodeFileID string `json:"wechat_qrcode_file_id"`
	IconFileID         string `json:"icon_file_id"`
}

type SiteUpdate struct {
	ICPNumber          *string `json:"icp_number"`
	ICPURL             *string `json:"icp_url"`
	PoliceNumber       *string `json:"police_number"`
	PoliceURL          *string `json:"police_url"`
	PoliceIconFileID   *string `json:"police_icon_file_id"`
	WechatName         *string `json:"wechat_name"`
	WechatGuide        *string `json:"wechat_guide"`
	WechatQRCodeFileID *string `json:"wechat_qrcode_file_id"`
	ConsoleURL         *string `json:"console_url"`
	PlatformName       *string `json:"platform_name"`
	IconFileID         *string `json:"icon_file_id"`
}

func (r *Repository) PublicSite(ctx context.Context) (PublicSite, error) {
	site, err := r.Site(ctx)
	return site.PublicSite, err
}

func (r *Repository) Site(ctx context.Context) (SiteSettings, error) {
	const q = `SELECT c.config_value, m.config_value, COALESCE(i.config_value, ''), SUBSTRING_INDEX(u.config_value, ',', 1), COALESCE(s.config_value, ''), IFNULL(NULLIF(p.public_site_icon_storage_id,0),''),
		p.wechat_name, p.wechat_guide, IFNULL(NULLIF(p.wechat_qrcode_storage_id,0),''),
		p.icp_number, p.icp_url, p.police_number, p.police_url, IFNULL(NULLIF(p.police_icon_storage_id,0),''),
 COALESCE((SELECT config_value='1' FROM system_config WHERE singleton IS NULL AND config_key=?),0)
 FROM platform_setting AS p JOIN system_config c ON c.config_key=? JOIN system_config m ON m.config_key=? JOIN system_config u ON u.config_key=? LEFT JOIN system_config AS s ON s.config_key = ?
 LEFT JOIN system_config AS i ON i.config_key = ? WHERE p.id = ?`
	var result SiteSettings
	err := r.db.QueryRowContext(ctx, q, KeyShowAgencyAds, KeyConsoleOrigin, KeyProjectMCPOrigin, KeyPublicOrigins, KeyPlatformName, KeyIntegrationOrigin, singletonID).Scan(&result.ConsoleURL, &result.ProjectMCPOrigin, &result.IntegrationOrigin, &result.PublicURL, &result.PlatformName, &result.IconFileID,
		&result.WechatName, &result.WechatGuide, &result.WechatQRCodeFileID,
		&result.ICPNumber, &result.ICPURL, &result.PoliceNumber, &result.PoliceURL, &result.PoliceIconFileID, &result.ShowAgencyAds)
	if errors.Is(err, sql.ErrNoRows) {
		return SiteSettings{}, ErrMissingRow
	}
	if err != nil {
		return SiteSettings{}, fmt.Errorf("read public site settings: %w", err)
	}
	client, err := r.Storage(ctx)
	if err != nil {
		return result, nil
	}
	result.IconURL = SiteImage{FileID: result.IconFileID}.URL(ctx, client)
	result.WechatQRCodeURL = SiteImage{FileID: result.WechatQRCodeFileID}.URL(ctx, client)
	result.PoliceIconURL = SiteImage{FileID: result.PoliceIconFileID}.URL(ctx, client)
	// 只判断上架案例是否有当前存储来源的截图，默认请求不读取图集。
	const hasCases = `SELECT EXISTS(SELECT 1 FROM public_site_case c
		JOIN JSON_TABLE(c.storage_screenshots, '$[*]' COLUMNS (file_id BIGINT PATH '$')) refs ON TRUE
		JOIN storage_file f ON f.id=refs.file_id WHERE c.published=1 AND f.storage_origin=?)`
	if err := r.db.QueryRowContext(ctx, hasCases, client.Origin()).Scan(&result.HasCases); err != nil {
		slog.WarnContext(ctx, "读取上架案例状态失败", "err", err)
	}
	return result, nil
}

func (change SiteUpdate) HasFilingChange() bool {
	return change.ICPNumber != nil || change.ICPURL != nil || change.PoliceNumber != nil || change.PoliceURL != nil || change.PoliceIconFileID != nil
}

// 按本次提交字段合并后再校验，保证公安备案号和图标成对保存。
func (change SiteUpdate) applyFiling(site *SiteSettings) error {
	if !change.HasFilingChange() {
		return nil
	}
	if change.ICPNumber != nil {
		site.ICPNumber = strings.TrimSpace(*change.ICPNumber)
	}
	if change.PoliceNumber != nil {
		site.PoliceNumber = strings.TrimSpace(*change.PoliceNumber)
	}
	if change.PoliceIconFileID != nil {
		site.PoliceIconFileID = *change.PoliceIconFileID
	}
	if site.ICPNumber == "" || utf8.RuneCountInString(site.ICPNumber) > 128 {
		return fmt.Errorf("%w: 请填写不超过 128 个字符的 ICP 备案号", ErrInvalid)
	}
	if utf8.RuneCountInString(site.PoliceNumber) > 128 {
		return fmt.Errorf("%w: 公安备案号最多 128 个字符", ErrInvalid)
	}
	if (site.PoliceNumber == "") != (site.PoliceIconFileID == "") {
		return fmt.Errorf("%w: 请同时填写公安备案号并上传图标，或同时清除", ErrInvalid)
	}
	for _, field := range []struct {
		name, fallback string
		value, input   *string
	}{
		{"工信部", "https://beian.miit.gov.cn/", &site.ICPURL, change.ICPURL},
		{"公安", "https://beian.mps.gov.cn/#/query/webSearch", &site.PoliceURL, change.PoliceURL},
	} {
		if field.input != nil {
			*field.value = strings.TrimSpace(*field.input)
		}
		if *field.value == "" {
			*field.value = field.fallback
		}
		if !validFilingURL(*field.value) {
			return fmt.Errorf("%w: %s备案查询链接须为不包含账号密码的完整 HTTPS 地址，最多 2048 个字符", ErrInvalid, field.name)
		}
	}
	return nil
}

func validFilingURL(value string) bool {
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.HasSuffix(u.Host, ":") ||
		strings.Contains(value, "\\") || strings.IndexFunc(value, unicode.IsSpace) >= 0 || utf8.RuneCountInString(value) > 2048 {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		return err == nil && n > 0
	}
	return true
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
	if change.IconFileID != nil || change.WechatName != nil || change.WechatGuide != nil || change.WechatQRCodeFileID != nil || change.HasFilingChange() {
		var current SiteSettings
		if err := tx.QueryRowContext(ctx, `SELECT icp_number, icp_url, police_number, police_url, IFNULL(NULLIF(police_icon_storage_id,0),'')
			FROM platform_setting WHERE id=? FOR UPDATE`, singletonID).Scan(&current.ICPNumber, &current.ICPURL, &current.PoliceNumber, &current.PoliceURL, &current.PoliceIconFileID); err != nil {
			return fmt.Errorf("lock public site settings: %w", err)
		}
		if err := change.applyFiling(&current); err != nil {
			return err
		}
		const q = `UPDATE platform_setting SET
			public_site_icon_storage_id=COALESCE(?, public_site_icon_storage_id),
			wechat_name=COALESCE(?, wechat_name), wechat_guide=COALESCE(?, wechat_guide),
			wechat_qrcode_storage_id=COALESCE(?, wechat_qrcode_storage_id),
			icp_number=?, icp_url=?, police_number=?, police_url=?, police_icon_storage_id=COALESCE(?, police_icon_storage_id),
			updated_at=NOW(6) WHERE id=?`
		if _, err := tx.ExecContext(ctx, q, storageID(change.IconFileID), change.WechatName, change.WechatGuide, storageID(change.WechatQRCodeFileID),
			current.ICPNumber, current.ICPURL, current.PoliceNumber, current.PoliceURL, storageID(change.PoliceIconFileID), singletonID); err != nil {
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

// 未提交保持原值，空字符串清除已有图片。
func storageID(value *string) any {
	if value == nil {
		return nil
	}
	if *value == "" {
		return 0
	}
	return *value
}
