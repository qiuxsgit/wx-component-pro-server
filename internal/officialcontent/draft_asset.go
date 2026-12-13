package officialcontent

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg" // Register JPEG decoding for uploaded draft images.
	_ "image/png"  // Register PNG decoding for uploaded draft images.
	"net/http"
	"path"
	"strings"
	"unicode"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/gfs"
)

const MaxDraftAssetBytes = 10 << 20
const maxDraftAssetPixels = 40_000_000

type DraftAsset struct {
	ID          int64  `json:"id,string"`
	GFSFileID   int64  `json:"-"`
	GFSOrigin   string `json:"-"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
}

// DraftAsset reads persistent metadata without exposing a signed storage URL.
func (s *Service) DraftAsset(ctx context.Context, scope Scope, id int64) (DraftAsset, error) {
	return s.Jobs.draftAsset(ctx, scope, id)
}

func (s *Service) UploadDraftAsset(ctx context.Context, scope Scope, name string, data []byte) (DraftAsset, error) {
	asset, err := s.uploadDraftObject(ctx, scope, name, data)
	if err != nil {
		return DraftAsset{}, err
	}
	if err := s.Jobs.insertDraftAsset(ctx, scope, &asset); err != nil {
		return DraftAsset{}, err
	}
	return asset, nil
}

func (s *Service) uploadDraftObject(ctx context.Context, scope Scope, name string, data []byte) (DraftAsset, error) {
	contentType, err := draftAssetType(data)
	if err != nil {
		return DraftAsset{}, err
	}
	if err := scope.Recheck(ctx); err != nil {
		return DraftAsset{}, err
	}
	client, err := s.draftAssetStore(ctx)
	if err != nil {
		return DraftAsset{}, err
	}
	ext := ".jpg"
	if contentType == "image/png" {
		ext = ".png"
	}
	name = path.Base(name)
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.TrimSuffix(name, path.Ext(name)))
	if name == "" {
		name = "draft"
	}
	fileID, err := client.UploadObject(ctx, fmt.Sprintf("wxcp-draft-assets/%d/{{uuid}}%s", scope.TenantID, ext), name+ext, data)
	if err != nil {
		return DraftAsset{}, err
	}
	return DraftAsset{GFSFileID: fileID, GFSOrigin: client.Origin(), ContentType: contentType, Size: int64(len(data))}, nil
}

func (s *Service) ReadDraftAsset(ctx context.Context, scope Scope, id int64) ([]byte, string, error) {
	asset, err := s.DraftAsset(ctx, scope, id)
	if err != nil {
		return nil, "", err
	}
	client, err := s.draftAssetStore(ctx)
	if err != nil {
		return nil, "", err
	}
	if client.Origin() != asset.GFSOrigin {
		return nil, "", ErrNotFound
	}
	data, err := client.ReadObject(ctx, asset.GFSFileID, asset.Size)
	if err != nil {
		return nil, "", err
	}
	if int64(len(data)) != asset.Size || http.DetectContentType(data) != asset.ContentType {
		return nil, "", gfs.ErrObjectUnavailable
	}
	return data, asset.ContentType, nil
}

func (s *Service) draftAssetStore(ctx context.Context) (*gfs.Client, error) {
	if s.GFS == nil {
		return nil, gfs.ErrNotConfigured
	}
	return s.GFS(ctx)
}

func draftAssetType(data []byte) (string, error) {
	if len(data) == 0 || len(data) > MaxDraftAssetBytes {
		return "", InputError("请选择大小不超过 10 MB 的图片")
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || format != "png" && format != "jpeg" {
		return "", InputError("请选择有效的 JPG 或 PNG 图片")
	}
	if config.Width < 1 || config.Height < 1 || config.Width > maxDraftAssetPixels/config.Height {
		return "", InputError("图片像素最多为 4000 万")
	}
	if _, _, err := image.Decode(bytes.NewReader(data)); err != nil {
		return "", InputError("请选择有效的 JPG 或 PNG 图片")
	}
	return "image/" + format, nil
}

func (r *Repository) draftAsset(ctx context.Context, scope Scope, id int64) (DraftAsset, error) {
	var asset DraftAsset
	err := r.db.QueryRowContext(ctx, `SELECT id,gfs_file_id,gfs_origin,content_type,byte_size FROM official_draft_asset
		WHERE id=? AND tenant_id=? AND appid=?`, id, scope.TenantID, scope.AppID).
		Scan(&asset.ID, &asset.GFSFileID, &asset.GFSOrigin, &asset.ContentType, &asset.Size)
	if errors.Is(err, sql.ErrNoRows) {
		return DraftAsset{}, ErrNotFound
	}
	return asset, err
}

func (r *Repository) insertDraftAsset(ctx context.Context, scope Scope, asset *DraftAsset) error {
	return r.insertDraftAssetWith(ctx, r.db, scope, asset)
}

type draftAssetWriter interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func (r *Repository) insertDraftAssetWith(ctx context.Context, writer draftAssetWriter, scope Scope, asset *DraftAsset) error {
	return r.ids.Insert(ctx, "official_draft_asset", func(id int64) error {
		asset.ID = id
		_, err := writer.ExecContext(ctx, `INSERT INTO official_draft_asset
			(id,tenant_id,appid,gfs_file_id,gfs_origin,content_type,byte_size) VALUES (?,?,?,?,?,?,?)`,
			id, scope.TenantID, scope.AppID, asset.GFSFileID, asset.GFSOrigin, asset.ContentType, asset.Size)
		return err
	})
}
