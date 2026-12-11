package officialcontent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/gfs"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

var (
	ErrAccountType = errors.New("此微信账号不支持公众号内容管理")
	ErrReauthorize = errors.New("需要重新授权公众号")
	ErrPermission  = errors.New("微信未授予对应权限集")
	ErrRevision    = errors.New("草稿有更新，请重新读取后操作")
	ErrDraftBusy   = errors.New("该草稿还有发布任务待处理")
	ErrNotFound    = errors.New("记录不存在")
)

type InputError string

func (e InputError) Error() string { return string(e) }

type TokenProvider interface {
	Token(context.Context, string) (string, error)
	Invalidate(context.Context, string) error
}

type ProfileStore interface {
	GetProfile(context.Context, string) (*authorizer.Profile, error)
}

type Scope struct {
	TenantID int64
	AppID    string
	Recheck  func(context.Context) error
}

type Deps struct {
	Wx       *wxopen.Client
	Tokens   TokenProvider
	Profiles ProfileStore
	Cache    cache.Cache
	Jobs     *Repository
	GFS      func(context.Context) (*gfs.Client, error)
}

type Service struct{ Deps }

func New(d Deps) *Service { return &Service{d} }

type Capability struct {
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
}

type Capabilities struct {
	Material Capability `json:"material"`
	Draft    Capability `json:"draft"`
	Publish  Capability `json:"publish"`
}

func (s *Service) Capabilities(ctx context.Context, appID string) (Capabilities, error) {
	profile, err := s.Profiles.GetProfile(ctx, appID)
	if err != nil {
		return Capabilities{}, err
	}
	if profile.AccountType != 1 {
		return Capabilities{}, ErrAccountType
	}
	if profile.AuthStatus != authorizer.AuthStatusAuthorized {
		blocked := Capability{Reason: "reauthorize"}
		return Capabilities{Material: blocked, Draft: blocked, Publish: blocked}, nil
	}
	material := Capability{Available: len(profile.FuncIDs) == 0 || slices.Contains(profile.FuncIDs, 11) || slices.Contains(profile.FuncIDs, 100)}
	if !material.Available {
		material.Reason = "permission"
	}
	publish := Capability{Available: len(profile.FuncIDs) == 0 || slices.Contains(profile.FuncIDs, 7)}
	if !publish.Available {
		publish.Reason = "permission"
	}
	return Capabilities{Material: material, Draft: material, Publish: publish}, nil
}

func (s *Service) token(ctx context.Context, appID string, publish bool) (string, error) {
	caps, err := s.Capabilities(ctx, appID)
	if err != nil {
		return "", err
	}
	capability := caps.Material
	if publish {
		capability = caps.Publish
	}
	if capability.Reason == "reauthorize" {
		return "", ErrReauthorize
	}
	if !capability.Available {
		return "", ErrPermission
	}
	return s.Tokens.Token(ctx, appID)
}

func officialCall[T any](ctx context.Context, s *Service, appID string, publish bool, call func(string) (T, error)) (T, error) {
	token, err := s.token(ctx, appID, publish)
	if err != nil {
		var empty T
		return empty, err
	}
	return retryOfficial(ctx, s, appID, publish, token, call)
}

func retryOfficial[T any](ctx context.Context, s *Service, appID string, publish bool, token string, call func(string) (T, error)) (T, error) {
	result, err := call(token)
	if !wxopen.IsTokenInvalid(err) {
		return result, err
	}
	if refreshErr := s.Tokens.Invalidate(ctx, appID); refreshErr != nil {
		return result, err
	}
	fresh, refreshErr := s.token(ctx, appID, publish)
	if refreshErr != nil {
		return result, err
	}
	return call(fresh)
}

func validMaterial(kind string) bool {
	return kind == "image" || kind == "voice" || kind == "video" || kind == "news"
}

func (s *Service) ListMaterials(ctx context.Context, appID, kind string, offset, count int) (wxopen.OfficialPage, error) {
	if !validMaterial(kind) {
		return wxopen.OfficialPage{}, InputError("请选择素材类型")
	}
	return officialCall(ctx, s, appID, false, func(token string) (wxopen.OfficialPage, error) {
		return s.Wx.ListOfficialMaterials(ctx, token, kind, offset, count)
	})
}

func (s *Service) GetMaterial(ctx context.Context, appID, kind, mediaID string) (wxopen.OfficialMaterial, error) {
	if !validMaterial(kind) || mediaID == "" {
		return wxopen.OfficialMaterial{}, InputError("请选择要查看的素材")
	}
	return officialCall(ctx, s, appID, false, func(token string) (wxopen.OfficialMaterial, error) {
		return s.Wx.GetOfficialMaterial(ctx, token, mediaID)
	})
}

func (s *Service) ReadMaterialFile(ctx context.Context, appID, kind, mediaID string) ([]byte, string, error) {
	item, err := s.GetMaterial(ctx, appID, kind, mediaID)
	if err != nil {
		return nil, "", err
	}
	if kind == "video" && item.DownloadURL != "" {
		item.Bytes, item.ContentType, err = s.Wx.FetchOfficialVideo(ctx, item.DownloadURL)
		if err != nil {
			return nil, "", err
		}
	}
	if len(item.Bytes) == 0 || kind == "news" {
		return nil, "", ErrNotFound
	}
	contentType := http.DetectContentType(item.Bytes)
	if strings.HasPrefix(contentType, kind+"/") || kind == "voice" && strings.HasPrefix(contentType, "audio/") {
		return item.Bytes, contentType, nil
	}
	if contentType == "application/octet-stream" && kind == "voice" {
		return item.Bytes, contentType, nil
	}
	return nil, "", errors.New("微信未返回可播放的素材")
}

type MaterialUpload struct {
	Kind, Name, Title, Description string
	Size                           int64
	File                           io.ReadSeeker
}

func (s *Service) UploadMaterial(ctx context.Context, scope Scope, in MaterialUpload, inline bool) (wxopen.OfficialUpload, error) {
	if err := validateUpload(in, inline); err != nil {
		return wxopen.OfficialUpload{}, err
	}
	return officialCall(ctx, s, scope.AppID, false, func(token string) (wxopen.OfficialUpload, error) {
		if err := scope.Recheck(ctx); err != nil {
			return wxopen.OfficialUpload{}, err
		}
		if _, err := in.File.Seek(0, io.SeekStart); err != nil {
			return wxopen.OfficialUpload{}, err
		}
		if inline {
			return s.Wx.UploadOfficialArticleImage(ctx, token, in.Name, in.File)
		}
		return s.Wx.UploadOfficialMaterial(ctx, token, in.Kind, in.Name, in.Title, in.Description, in.File)
	})
}

func validateUpload(in MaterialUpload, inline bool) error {
	var ext []string
	limit := int64(10 << 20)
	switch in.Kind {
	case "image":
		ext = []string{".jpg", ".jpeg", ".png", ".gif", ".bmp"}
		if inline {
			ext = ext[:3]
			limit = 1 << 20
		}
	case "voice":
		ext, limit = []string{".mp3", ".amr", ".wav", ".wma"}, 2<<20
	case "video":
		ext = []string{".mp4"}
		if strings.TrimSpace(in.Title) == "" || strings.TrimSpace(in.Description) == "" {
			return InputError("请填写视频标题和说明")
		}
	default:
		return InputError("请选择图片、语音或视频")
	}
	if in.Size < 1 || in.Size > limit {
		return InputError(fmt.Sprintf("文件必须小于或等于 %d MB", limit>>20))
	}
	if !slices.Contains(ext, strings.ToLower(filepath.Ext(in.Name))) {
		return InputError("文件格式与素材类型不匹配")
	}
	var signature [512]byte
	n, err := in.File.Read(signature[:])
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if _, err := in.File.Seek(0, io.SeekStart); err != nil {
		return err
	}
	typ := http.DetectContentType(signature[:n])
	switch in.Kind {
	case "image":
		if !slices.Contains([]string{"image/jpeg", "image/png", "image/gif", "image/bmp"}, typ) || inline && typ != "image/jpeg" && typ != "image/png" {
			return InputError("图片内容与素材类型不匹配")
		}
	case "video":
		if n < 12 || !bytes.Equal(signature[4:8], []byte("ftyp")) {
			return InputError("请选择 MP4 视频")
		}
	case "voice":
		if !strings.HasPrefix(typ, "audio/") && typ != "application/octet-stream" {
			return InputError("语音内容与素材类型不匹配")
		}
	}
	return nil
}

func (s *Service) DeleteMaterial(ctx context.Context, scope Scope, kind, id string) error {
	if !validMaterial(kind) || kind == "news" || id == "" {
		return InputError("请选择可删除的素材")
	}
	item, err := s.GetMaterial(ctx, scope.AppID, kind, id)
	if err != nil {
		return err
	}
	if item.Articles != nil || len(item.Bytes) == 0 && item.DownloadURL == "" {
		return InputError("历史图文仅支持查看")
	}
	_, err = officialCall(ctx, s, scope.AppID, false, func(token string) (struct{}, error) {
		if err := scope.Recheck(ctx); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, s.Wx.DeleteOfficialMaterial(ctx, token, id)
	})
	return err
}
