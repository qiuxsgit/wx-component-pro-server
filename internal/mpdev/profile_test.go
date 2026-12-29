package mpdev_test

import (
	"context"
	"errors"
	"io"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type profileStore struct{ p authorizer.Profile }

func (s *profileStore) GetProfile(context.Context, string) (*authorizer.Profile, error) {
	return &s.p, nil
}

type basicClient struct {
	fakeWx
	unknown bool
}

func (c *basicClient) MPBasicInfo(context.Context, string) (*wxopen.MPBasicInfo, error) {
	org := 1
	if c.unknown {
		org = 9
	}
	return &wxopen.MPBasicInfo{AppID: "wx", Nickname: "新名称", PrincipalType: &org}, nil
}

func TestProfileReadback(t *testing.T) {
	p := &profileStore{authorizer.Profile{AccountType: 2, AuthStatus: 1, FuncIDs: []int{30, 31}, HeadImg: "old"}}
	db := &profileData{}
	svc := mpdev.NewService(mpdev.Deps{Profiles: p, Wx: &basicClient{}, AuthToken: fakeAuthToken{value: "token"}, ProfileData: db})
	out, err := svc.MPBasicInfo(t.Context(), "wx")
	if err != nil || !out.CanCheckName || db.name != "新名称" || db.head != "" {
		t.Fatal(out, err, db)
	}
}

func TestProfilePermissions(t *testing.T) {
	p := &profileStore{authorizer.Profile{AccountType: 2, AuthStatus: 1, FuncIDs: []int{18}}}
	svc := mpdev.NewService(mpdev.Deps{Profiles: p})
	ctx := t.Context()
	mustErrIs(t, svc.SetMPSignature(ctx, "wx", "茶叶购买"), mpdev.ErrCategoryPermission)
	p.p.FuncIDs = []int{30}
	mustErrIs(t, svc.SetMPSearchable(ctx, "wx", false), mpdev.ErrAuditCategoryPermission)
	_, err := svc.CheckMPName(ctx, "wx", "山屿")
	mustErrIs(t, err, mpdev.ErrNameCheckPermission)
	p.p.AuthStatus = 0
	_, err = svc.MPBasicInfo(ctx, "wx")
	mustErrIs(t, err, authorizer.ErrNeedReauth)
}

type profileData struct {
	audit      int64
	name, head string
}

func (p *profileData) SyncIdentity(_ context.Context, _ string, nick, head string, _ int8) error {
	p.name, p.head = nick, head
	return nil
}
func (p *profileData) MPNameAuditID(context.Context, string) (int64, error) { return p.audit, nil }
func (p *profileData) SaveMPNameAudit(_ context.Context, _ string, id int64) error {
	p.audit = id
	return nil
}

type nameClient struct {
	basicClient
	uploads int
	status  int
	nextID  int64
}

func (c *nameClient) UploadCategoryFile(_ context.Context, token, name string, _ io.Reader) (string, error) {
	c.uploads++
	return token + name, nil
}
func (c *nameClient) SetMPName(_ context.Context, _, _, _ string, _ []string) (*wxopen.MPNameResult, error) {
	return &wxopen.MPNameResult{AuditID: c.nextID}, nil
}
func (c *nameClient) MPNameStatus(_ context.Context, _ string, _ int64) (*wxopen.MPNameAudit, error) {
	return &wxopen.MPNameAudit{Status: c.status, Nickname: "山屿"}, nil
}

func TestProfilePendingName(t *testing.T) {
	ctx := t.Context()
	p := &profileStore{authorizer.Profile{AccountType: 2, AuthStatus: 1, FuncIDs: []int{30}}}
	db := &profileData{}
	client := &nameClient{nextID: 123, status: 1}
	svc := mpdev.NewService(mpdev.Deps{Profiles: p, ProfileData: db, Wx: client, AuthToken: fakeAuthToken{value: "token"}})
	submit := func() (*mpdev.NameResult, error) {
		return svc.SetMPName(ctx, "wx", "山屿", "license", []mpdev.ProfileImage{{Name: "proof.jpg", Data: []byte("image")}})
	}
	client.unknown = true
	_, err := submit()
	if !errors.Is(err, mpdev.ErrNameProof) || client.uploads != 0 {
		t.Fatal(err, client.uploads)
	}
	client.unknown = false
	out, err := submit()
	if err != nil || !out.Pending || db.audit != 123 {
		t.Fatal(out, db, err)
	}
	view, err := svc.MPBasicInfo(ctx, "wx")
	if err != nil || view.Audit.Status != 1 || view.Nickname != "新名称" {
		t.Fatal(view, err)
	}
	_, err = submit()
	if !errors.Is(err, mpdev.ErrNamePending) || client.uploads != 1 {
		t.Fatal(err, client.uploads)
	}
	client.status = 2
	client.nextID = 0
	out, err = submit()
	if err != nil || out.Pending || db.audit != 0 {
		t.Fatal(out, db, err)
	}
}

type oaClient struct {
	nameClient
	media, signature string
}

func (c *oaClient) SetMPAvatar(_ context.Context, token, media string) error {
	c.media = token + ":" + media
	return nil
}
func (c *oaClient) SetMPSignature(_ context.Context, token, text string) error {
	c.signature = token + ":" + text
	return nil
}

func TestOAProfile(t *testing.T) {
	ctx := t.Context()
	p := &profileStore{authorizer.Profile{AccountType: 1, AuthStatus: 1, FuncIDs: []int{3}}}
	db := &profileData{audit: 123}
	client := &oaClient{}
	s := mpdev.NewService(mpdev.Deps{Profiles: p, ProfileData: db, Wx: client, AuthToken: fakeAuthToken{value: "oa"}})
	if _, err := s.OABasicInfo(ctx, "other"); err == nil || db.name != "" {
		t.Fatal(err, db)
	}
	for _, kind := range []int8{0, 2} {
		p.p.ServiceType = kind
		info, err := s.OABasicInfo(ctx, "wx")
		if err != nil || info.Nickname != "新名称" || db.name != info.Nickname {
			t.Fatal(info, err, db)
		}
	}
	allow := func() bool { return true }
	if err := s.SetOAAvatar(ctx, "wx", mpdev.ProfileImage{Name: "a.png"}, allow); err != nil || client.media != "oa:oaa.png" {
		t.Fatal(err, client.media)
	}
	if err := s.SetOASignature(ctx, "wx", "日常购物", allow); err != nil || client.signature != "oa:日常购物" {
		t.Fatal(err, client.signature)
	}
	mustErrIs(t, s.SetMPSignature(ctx, "wx", "日常购物"), mpdev.ErrNotMiniProgram)
	p.p.FuncIDs = []int{30}
	mustErrIs(t, s.SetOAAvatar(ctx, "wx", mpdev.ProfileImage{}, allow), mpdev.ErrOAProfilePermission)
	p.p.AuthStatus = 0
	mustErrIs(t, s.SetOASignature(ctx, "wx", "不该写入", allow), authorizer.ErrNeedReauth)
	p.p.AuthStatus = 1
	p.p.AccountType = 2
	p.p.FuncIDs = []int{3}
	mustErrIs(t, s.SetOASignature(ctx, "wx", "不该写入", allow), mpdev.ErrNotOfficialAccount)
	if client.uploads != 1 || client.signature != "oa:日常购物" {
		t.Fatal(client)
	}
}

func TestOAProfileOwnershipBeforeWrite(t *testing.T) {
	p := &profileStore{authorizer.Profile{AccountType: 1, AuthStatus: 1, FuncIDs: []int{3}}}
	client := &oaClient{}
	s := mpdev.NewService(mpdev.Deps{Profiles: p, Wx: client, AuthToken: fakeAuthToken{value: "oa"}})
	// 临时素材上传返回时，账号已迁往其他工作空间。
	stillOwned := func() bool { return client.uploads == 0 }
	err := s.SetOAAvatar(t.Context(), "wx", mpdev.ProfileImage{Name: "a.png"}, stillOwned)
	mustErrIs(t, err, mpdev.ErrOAProfileWriteDenied)
	mustErrIs(t, s.SetOASignature(t.Context(), "wx", "不该写入", stillOwned), mpdev.ErrOAProfileWriteDenied)
	if client.uploads != 1 || client.media != "" || client.signature != "" {
		t.Fatal(client)
	}
}
