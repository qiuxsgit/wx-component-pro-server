package filestorage

import (
	"context"

	"errors"

	"net/url"
	"path"
	"strconv"
	"strings"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/gfs"
)

type gfsStore struct{ client *gfs.Client }

func newGFS(c Config) (*gfsStore, error) {
	client, err := gfs.New(gfs.Config{URL: c.URL, AppID: c.AppID, AppSecret: c.Secret})
	return &gfsStore{client}, err
}

func gfsID(key string) (int64, error) {
	id, err := strconv.ParseInt(key, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != key {
		return 0, ErrInvalid
	}
	return id, nil
}

func (g *gfsStore) form(key string, _ Request) Form {
	// GFS generates a fresh suffix for each upload, so replay cannot overwrite the accepted object.
	ext := path.Ext(key)
	signed := g.client.UploadPolicy(strings.TrimSuffix(key, ext) + "-{{uuid}}" + ext)
	p := signed.PolicyData
	return Form{URL: signed.GFSHost + "/v1/upload", ExpiresAt: p.Timestamp + int64(p.Expire), Fields: map[string]string{
		"appId": p.AppID, "policy": p.Policy, "signature": p.Signature, "timestamp": strconv.FormatInt(p.Timestamp, 10), "nonce": p.Nonce, "expire": strconv.Itoa(p.Expire),
	}}
}

func (g *gfsStore) verify(ctx context.Context, key, target string, req Request) error {
	id, err := gfsID(key)
	if err != nil {
		return err
	}
	addr, err := g.client.CheckedURL(ctx, id, path.Dir(target), req.ContentType == "video/mp4")
	if errors.Is(err, gfs.ErrInvalidObject) {
		return ErrInvalid
	}
	if err != nil {
		return ErrUnavailable
	}
	u, err := url.Parse(addr)
	ext := path.Ext(target)
	if err != nil || path.Clean(u.Path) != u.Path || path.Dir(u.Path) != "/"+path.Dir(target) || !strings.HasPrefix(u.Path, "/"+strings.TrimSuffix(target, ext)+"-") || path.Ext(u.Path) != ext {
		return ErrInvalid
	}
	m, err := g.client.Metadata(ctx, id)
	if errors.Is(err, gfs.ErrInvalidObject) {
		return ErrInvalid
	}
	if err != nil {
		return ErrUnavailable
	}
	if req.ContentType == "video/mp4" {
		if m.Size != req.Size || m.ContentType != req.ContentType {
			return ErrInvalid
		}
		return verifyVideo(ctx, addr)
	}
	return verifyImage(req, m.Size, m.ContentType, m.Image.Format, m.Image.Width, m.Image.Height)
}

func (g *gfsStore) save(ctx context.Context, key, name string, data []byte) (string, error) {
	id, err := g.client.UploadObject(ctx, key, name, data)
	if err != nil {
		return "", ErrUnavailable
	}
	return strconv.FormatInt(id, 10), nil
}

func (g *gfsStore) address(ctx context.Context, key, dir string, use ReadUse) (string, error) {
	id, err := gfsID(key)
	if err != nil {
		return "", err
	}
	if dir != "" || use != Preview {
		address, err := g.client.CheckedURL(ctx, id, dir, use == WeChat)
		if errors.Is(err, gfs.ErrInvalidObject) {
			return "", ErrInvalid
		}
		if err != nil {
			return "", ErrUnavailable
		}
		if use != Preview {
			return address, nil
		}
	}
	return g.client.ReadURL(id), nil
}

func (g *gfsStore) read(ctx context.Context, key, dir string, maxBytes int64, internal bool) ([]byte, error) {
	id, err := gfsID(key)
	if err != nil {
		return nil, err
	}
	data, err := g.client.ReadChecked(ctx, id, dir, internal, maxBytes)
	if err != nil {
		return nil, ErrUnavailable
	}
	return data, nil
}

func (g *gfsStore) delete(ctx context.Context, key, dir string) error {
	id, err := gfsID(key)
	if err != nil {
		return err
	}
	if err = g.client.DeleteObject(ctx, id, dir); err != nil {
		return ErrUnavailable
	}
	return nil
}
