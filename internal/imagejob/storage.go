package imagejob

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"strconv"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/filestorage"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

type File struct {
	ID          string `json:"id"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
}

type Storage interface {
	Origin() string
	Save(context.Context, int64, []byte, string) (string, error)
}

type PlatformStorage struct{ *filestorage.Service }

func (g PlatformStorage) Save(ctx context.Context, workspaceID int64, data []byte, format string) (string, error) {
	if format == "jpeg" {
		format = "jpg"
	}
	file, err := g.Service.Save(ctx, fmt.Sprintf("wxcp-draft-assets/%d", workspaceID), "generated-image."+format, data)
	if err != nil {
		return "", err
	}
	return strconv.FormatInt(file.ID, 10), nil
}

func saveImage(ctx context.Context, store Storage, workspaceID int64, data []byte) (*File, oaedit.ImageSpec, error) {
	// Adapters already verified the complete image. Only read its header to
	// derive the persisted MIME type and billable dimensions.
	var spec oaedit.ImageSpec
	cfg, kind, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || kind != "png" && kind != "jpeg" {
		return nil, spec, ErrStorage
	}
	id, err := store.Save(ctx, workspaceID, data, kind)
	if err != nil || id == "" {
		return nil, spec, ErrStorage
	}
	spec.Width, spec.Height = cfg.Width, cfg.Height
	return &File{ID: id, ContentType: "image/" + kind, Size: int64(len(data))}, spec, nil
}
