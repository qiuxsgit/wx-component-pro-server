package project

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/gfs"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

const maxIconBytes = 512 << 10

var ErrIcon = errors.New("请选择有效的 JPG 或 PNG 图标，文件不能超过 512 KB")

func iconFormat(data []byte) (string, error) {
	if len(data) > maxIconBytes {
		return "", ErrIcon
	}
	format := imageFormat(data)
	if format == "" {
		return "", ErrIcon
	}
	return format, nil
}

// Upload before opening the project transaction. The write rechecks permission.
func (s *Store) uploadIcon(ctx context.Context, a Actor, p *Project) (int64, string, error) {
	key := tenantperm.ProjectEdit
	if p.ID == 0 {
		key = tenantperm.ProjectCreate
	}
	if err := check(ctx, s.DB, a, p.ID, key); err != nil {
		return 0, "", err
	}
	format, err := iconFormat(p.IconImage)
	if err != nil {
		return 0, "", err
	}
	client, err := s.GFS(ctx)
	if err != nil {
		return 0, "", err
	}
	id, err := client.UploadObject(ctx, fmt.Sprintf("wxcp-project-icons/%d/{{uuid}}.%s", a.TenantID, format), "icon."+format, p.IconImage)
	if err != nil {
		return 0, "", err
	}
	return id, client.Origin(), nil
}

func (s *Store) ReadIcon(ctx context.Context, a Actor, pid int64) ([]byte, error) {
	if pid <= 0 {
		return nil, ErrInput
	}
	if err := check(ctx, s.DB, a, pid, tenantperm.ProjectRead); err != nil {
		return nil, err
	}
	var fileID int64
	var origin string
	err := s.DB.QueryRowContext(ctx, "SELECT icon_file_id,icon_origin FROM workspace_project WHERE tenant_id=? AND id=? AND icon_file_id>0", a.TenantID, pid).Scan(&fileID, &origin)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, tenant.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	client, err := s.GFS(ctx)
	if err != nil {
		return nil, err
	}
	if client.Origin() != origin {
		return nil, gfs.ErrObjectUnavailable
	}
	return client.ReadObject(ctx, fileID, maxIconBytes)
}
