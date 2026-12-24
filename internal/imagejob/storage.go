package imagejob

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"strconv"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/gfs"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

type File struct {
	Origin      string `json:"origin"`
	ID          string `json:"id"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
}

type Storage interface {
	Origin() string
	Save(context.Context, int64, []byte, string) (string, error)
}

type GFS struct{ *gfs.Client }

func (g GFS) Save(ctx context.Context, workspaceID int64, data []byte, format string) (string, error) {
	if format == "jpeg" {
		format = "jpg"
	}
	id, err := g.UploadObject(ctx, fmt.Sprintf("wxcp-draft-assets/%d/{{uuid}}.%s", workspaceID, format), "generated-image."+format, data)
	if err != nil {
		return "", err
	}
	return strconv.FormatInt(id, 10), nil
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
	return &File{Origin: store.Origin(), ID: id, ContentType: "image/" + kind, Size: int64(len(data))}, spec, nil
}
