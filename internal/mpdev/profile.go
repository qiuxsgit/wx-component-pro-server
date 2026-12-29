package mpdev

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

var ErrNameCheckPermission = errors.New("请确认小程序已授权微信认证权限（权限集 31）")

type ProfileData interface {
	SyncIdentity(ctx context.Context, appID, nick, head string, accountType int8) error
	MPNameAuditID(ctx context.Context, appID string) (int64, error)
	SaveMPNameAudit(ctx context.Context, appID string, audit int64) error
}

type ProfileClient interface {
	SetMPAvatar(context.Context, string, string) error
	SetMPName(context.Context, string, string, string, []string) (*wxopen.MPNameResult, error)
	MPNameStatus(context.Context, string, int64) (*wxopen.MPNameAudit, error)
	CheckMPName(context.Context, string, string) (*wxopen.MPNameCheck, error)
	MPBasicInfo(context.Context, string) (*wxopen.MPBasicInfo, error)
	MPSearchable(context.Context, string) (bool, error)
	SetMPSearchable(context.Context, string, bool) error
	SetMPSignature(context.Context, string, string) error
}

type BasicInfo struct {
	*wxopen.MPBasicInfo
	Audit        *wxopen.MPNameAudit `json:"audit,omitempty"`
	AuditError   string              `json:"audit_error,omitempty"`
	CanCheckName bool                `json:"can_check_name"`
}

func (s *Service) profileToken(ctx context.Context, id string, permission int) (string, *authorizer.Profile, error) {
	p, err := s.d.Profiles.GetProfile(ctx, id)
	if err != nil {
		return "", nil, err
	}
	if p.AccountType != accountTypeMiniProgram {
		return "", nil, ErrNotMiniProgram
	}
	if p.AuthStatus != authorizer.AuthStatusAuthorized {
		return "", nil, authorizer.ErrNeedReauth
	}
	if !slices.Contains(p.FuncIDs, permission) {
		if permission == 31 {
			return "", nil, ErrNameCheckPermission
		}
		if permission == 18 {
			return "", nil, ErrAuditCategoryPermission
		}
		return "", nil, ErrCategoryPermission
	}
	token, err := s.d.AuthToken.Token(ctx, id)
	return token, p, err
}

func (s *Service) MPBasicInfo(ctx context.Context, id string) (*BasicInfo, error) {
	token, p, err := s.profileToken(ctx, id, 30)
	if err != nil {
		return nil, err
	}
	data, err := s.readProfile(ctx, id, token, p)
	if err != nil {
		return nil, err
	}
	info := &BasicInfo{MPBasicInfo: data, CanCheckName: slices.Contains(p.FuncIDs, 31)}
	info.Audit, err = s.nameAudit(ctx, id, token)
	if err != nil {
		info.AuditError = "暂时无法查询名称审核进度。"
	}
	return info, nil
}

func (s *Service) readProfile(ctx context.Context, id, token string, p *authorizer.Profile) (*wxopen.MPBasicInfo, error) {
	data, err := s.d.Wx.MPBasicInfo(ctx, token)
	if err != nil {
		return nil, err
	}
	if data.AppID != id {
		return nil, errors.New("微信返回的账号与请求不符")
	}
	var head string
	if data.Head != nil {
		head = data.Head.URL
	}
	if data.Nickname != "" && data.Nickname != p.NickName || head != "" && head != p.HeadImg {
		if err := s.d.ProfileData.SyncIdentity(ctx, id, data.Nickname, head, p.AccountType); err != nil {
			return nil, err
		}
	}
	return data, nil
}

func (s *Service) CheckMPName(ctx context.Context, id, name string) (*wxopen.MPNameCheck, error) {
	token, _, err := s.profileToken(ctx, id, 31)
	if err != nil {
		return nil, err
	}
	return s.d.Wx.CheckMPName(ctx, token, name)
}

func (s *Service) MPSearchable(ctx context.Context, id string) (bool, error) {
	token, _, err := s.profileToken(ctx, id, 18)
	if err != nil {
		return false, err
	}
	return s.d.Wx.MPSearchable(ctx, token)
}

func (s *Service) SetMPSearchable(ctx context.Context, id string, searchable bool) error {
	token, _, err := s.profileToken(ctx, id, 18)
	if err != nil {
		return err
	}
	return s.d.Wx.SetMPSearchable(ctx, token, searchable)
}

func (s *Service) SetMPSignature(ctx context.Context, id, signature string) error {
	token, _, err := s.profileToken(ctx, id, 30)
	if err != nil {
		return err
	}
	return s.d.Wx.SetMPSignature(ctx, token, signature)
}

var (
	ErrNamePending = errors.New("名称正在提交或审核中，请刷新查看进度")
	ErrNameSave    = errors.New("微信已受理改名，但审核单保存失败，请到微信公众平台核对，勿重复提交")
	ErrNameProof   = errors.New("请按当前小程序主体提交对应的身份证或营业执照")
	ErrSameName    = errors.New("新名称与当前名称相同")
)

type ProfileImage struct {
	Name string
	Data []byte
}
type NameResult struct {
	Pending bool   `json:"pending"`
	Wording string `json:"wording,omitempty"`
}

func (s *Service) nameAudit(ctx context.Context, id, token string) (*wxopen.MPNameAudit, error) {
	audit, err := s.d.ProfileData.MPNameAuditID(ctx, id)
	if err != nil || audit == 0 {
		return nil, err
	}
	return s.d.Wx.MPNameStatus(ctx, token, audit)
}

func (s *Service) SetMPAvatar(ctx context.Context, id string, image ProfileImage) error {
	token, _, err := s.profileToken(ctx, id, 30)
	if err != nil {
		return err
	}
	return s.uploadAvatar(ctx, token, image, nil)
}

func (s *Service) uploadAvatar(ctx context.Context, token string, image ProfileImage, canWrite func() bool) error {
	media, err := s.d.Wx.UploadCategoryFile(ctx, token, image.Name, bytes.NewReader(image.Data))
	if err != nil {
		return err
	}
	// 上传临时素材可能耗时，修改公开头像前再确认账号归属。
	if canWrite != nil && !canWrite() {
		return ErrOAProfileWriteDenied
	}
	return s.d.Wx.SetMPAvatar(ctx, token, media)
}

func (s *Service) SetMPName(ctx context.Context, id, name, proof string, images []ProfileImage) (*NameResult, error) {
	token, _, err := s.profileToken(ctx, id, 30)
	if err != nil {
		return nil, err
	}
	// 两端可能同时提交同一账号，先串行检查微信审核状态，再发送证明。
	key, owner := "wxcp:mp:name:"+id, rand.Text()
	ok, err := s.d.Cache.SetNX(ctx, key, owner, time.Minute)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNamePending
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := s.d.Cache.ReleaseLock(cleanup, key, owner); err != nil {
			s.d.Logger.Error("释放小程序名称锁失败", "appid", id, "err", err)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	audit, err := s.nameAudit(ctx, id, token)
	if err != nil {
		return nil, err
	}
	if audit != nil && audit.Status == 1 {
		return nil, ErrNamePending
	}
	current, err := s.d.Wx.MPBasicInfo(ctx, token)
	if err != nil {
		return nil, err
	}
	if current.AppID != id || current.PrincipalType == nil || len(images) == 0 {
		return nil, ErrNameProof
	}
	principal := *current.PrincipalType
	if principal < 0 || principal > 4 || (principal == 0) != (proof == "id_card") {
		return nil, ErrNameProof
	}
	if current.Nickname == name {
		return nil, ErrSameName
	}
	media := make([]string, len(images))
	for i, img := range images {
		media[i], err = s.d.Wx.UploadCategoryFile(ctx, token, img.Name, bytes.NewReader(img.Data))
		if err != nil {
			return nil, err
		}
	}
	result, err := s.d.Wx.SetMPName(ctx, token, name, proof, media)
	if err != nil {
		return nil, err
	}
	save, done := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer done()
	if err := s.d.ProfileData.SaveMPNameAudit(save, id, result.AuditID); err != nil {
		s.d.Logger.Error("保存小程序名称审核单失败", "appid", id, "audit_id", result.AuditID, "err", err)
		return nil, ErrNameSave
	}
	return &NameResult{Pending: result.AuditID != 0, Wording: result.Wording}, nil
}
