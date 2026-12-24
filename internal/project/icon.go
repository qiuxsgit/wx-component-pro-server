package project

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"strings"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/filestorage"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

const maxIconBytes = 512 << 10

func uploadScope(a Actor, pid int64, icon bool, name string) filestorage.Scope {
	scope := filestorage.Scope{Owner: fmt.Sprintf("project:%d:%d:%d", a.TenantID, a.UserID, pid)}
	if icon {
		scope.Owner += ":icon"
		scope.Dir = fmt.Sprintf("wxcp-project-icons/%d", a.TenantID)
		scope.MaxBytes = maxIconBytes
		scope.Formats = []string{"jpeg", "png"}
	} else {
		format := "jpeg"
		if strings.EqualFold(path.Ext(name), ".png") {
			format = "png"
		}
		scope.Owner += ":node:" + format
		scope.Dir = fmt.Sprintf("wxcp-projects/%d", pid)
		scope.MaxBytes = maxImage
		scope.Formats = []string{format}
	}
	return scope
}

func (s *Store) UploadScope(ctx context.Context, a Actor, pid int64, icon bool, name string) (filestorage.Scope, error) {
	permission := tenantperm.ProjectEdit
	if pid == 0 {
		if !icon {
			return filestorage.Scope{}, ErrInput
		}
		permission = tenantperm.ProjectCreate
	}
	if err := check(ctx, s.DB, a, pid, permission); err != nil {
		return filestorage.Scope{}, err
	}
	return uploadScope(a, pid, icon, name), nil
}

func (s *Store) IconURL(ctx context.Context, a Actor, pid int64) (string, error) {
	if pid <= 0 {
		return "", ErrInput
	}
	if err := check(ctx, s.DB, a, pid, tenantperm.ProjectRead); err != nil {
		return "", err
	}
	var fileID int64
	err := s.DB.QueryRowContext(ctx, "SELECT icon_storage_id FROM workspace_project WHERE tenant_id=? AND id=? AND icon_storage_id>0", a.TenantID, pid).Scan(&fileID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", tenant.ErrNotFound
	}
	if err != nil {
		return "", err
	}
	service, err := s.Storage(ctx)
	if err != nil {
		return "", err
	}
	return service.URL(ctx, fileID, "", filestorage.Preview)
}
