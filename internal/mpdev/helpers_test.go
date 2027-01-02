package mpdev_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpversion"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// fakeVersions 是 VersionStore 的内存实现。插入顺序即时间顺序 ——
// 真实仓储按 created_at 倒序，这里用切片尾部代表"最新"。
type fakeVersions struct {
	rows      []*mpversion.Version
	nextID    int64
	insertErr error
	updateErr error
}

func (f *fakeVersions) Insert(_ context.Context, v *mpversion.Version) error {
	if f.insertErr != nil {
		return f.insertErr
	}
	f.nextID++
	v.ID = f.nextID
	v.CreatedAt = time.Now()
	cp := *v
	f.rows = append(f.rows, &cp)
	return nil
}

func (f *fakeVersions) Latest(_ context.Context, appID string) (*mpversion.Version, error) {
	for i := len(f.rows) - 1; i >= 0; i-- {
		if f.rows[i].AuthorizerAppID == appID {
			return f.rows[i], nil
		}
	}
	return nil, mpversion.ErrNotFound
}

func (f *fakeVersions) LatestByStage(_ context.Context, appID, stage string) (*mpversion.Version, error) {
	for i := len(f.rows) - 1; i >= 0; i-- {
		if f.rows[i].AuthorizerAppID == appID && f.rows[i].Stage == stage {
			return f.rows[i], nil
		}
	}
	return nil, mpversion.ErrNotFound
}

func (f *fakeVersions) List(_ context.Context, appID string, onlyAudited bool, limit, offset int) ([]*mpversion.Version, error) {
	var out []*mpversion.Version
	for i := len(f.rows) - 1; i >= 0; i-- {
		r := f.rows[i]
		if r.AuthorizerAppID != appID || (onlyAudited && r.AuditID == 0) {
			continue
		}
		out = append(out, r)
	}
	if offset >= len(out) {
		return nil, nil
	}
	out = out[offset:]
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (f *fakeVersions) Count(_ context.Context, appID string, onlyAudited bool) (int, error) {
	n := 0
	for _, r := range f.rows {
		if r.AuthorizerAppID == appID && (!onlyAudited || r.AuditID != 0) {
			n++
		}
	}
	return n, nil
}

func (f *fakeVersions) Update(_ context.Context, v *mpversion.Version) error {
	if f.updateErr != nil {
		return f.updateErr
	}
	for i, r := range f.rows {
		if r.ID == v.ID {
			cp := *v
			f.rows[i] = &cp
			return nil
		}
	}
	return mpversion.ErrNotFound
}

// fakeProfiles 只回答"这个 appid 是什么类型的账号"。
type fakeProfiles struct {
	funcIDs     []int
	accountType int8
	notFound    bool
}

func (f *fakeProfiles) GetProfile(_ context.Context, appID string) (*authorizer.Profile, error) {
	if f.notFound {
		return nil, authorizer.ErrNotFound
	}
	return &authorizer.Profile{AppID: appID, AccountType: f.accountType, FuncIDs: f.funcIDs}, nil
}

type fakeToken struct {
	value string
	err   error
}

func (f fakeToken) Token(context.Context) (string, error) { return f.value, f.err }

type fakeAuthToken struct {
	value string
	err   error
}

func (f fakeAuthToken) Token(context.Context, string) (string, error) { return f.value, f.err }

// fakeWx 记录调用并返回预置结果。零值表示"调用成功、返回零值"。
type fakeWx struct {
	businessRead    func(token string) (*wxopen.BusinessDomainSettings, error)
	businessWrite   func(token, action string, domains []string) error
	componentDomain func(token, kind, action string, d []string, both bool) (*wxopen.ComponentDomains, error)
	mpdev.ProfileClient
	commitErr     error
	commitCalls   int
	auditID       int64
	auditDesc     string
	auditErr      error
	undoErr       error
	undoCalls     int
	releaseHook   func(context.Context)
	releaseErr    error
	releaseCalls  int
	revertCalls   int
	revertArg     string
	latestAudit   *wxopen.AuditStatus
	latestCalls   int
	latestErr     error
	history       []wxopen.HistoryVersion
	historyErr    error
	privacy       *wxopen.PrivacySetting
	privacyReads  int
	readbackErr   error
	setPrivacyIn  []wxopen.PrivacySettingItem
	setPrivacySDK json.RawMessage
	qrcode        []byte
	domains       *wxopen.Domains
	domainWrite   wxopen.Domains
	domainErr     error
	effectiveErr  error
}

func (f *fakeWx) GetTemplateDraftList(context.Context, string) ([]wxopen.TemplateDraft, error) {
	return []wxopen.TemplateDraft{{DraftID: 1, UserVersion: "1.0"}}, nil
}

func (f *fakeWx) AddToTemplate(context.Context, string, int64, int) error { return nil }

func (f *fakeWx) GetTemplateList(context.Context, string, int) ([]wxopen.Template, error) {
	return []wxopen.Template{{TemplateID: 9, UserVersion: "1.0"}}, nil
}

func (f *fakeWx) DeleteTemplate(context.Context, string, int64) error { return nil }

func (f *fakeWx) Commit(context.Context, string, wxopen.CommitInput) error {
	f.commitCalls++
	return f.commitErr
}

func (f *fakeWx) GetQRCode(context.Context, string, string) ([]byte, string, error) {
	return f.qrcode, "image/jpeg", nil
}

func (f *fakeWx) SubmitAudit(_ context.Context, _ string, in wxopen.SubmitAuditInput) (int64, error) {
	f.auditDesc = in.VersionDesc
	if f.auditErr != nil {
		return 0, f.auditErr
	}
	return f.auditID, nil
}

func (f *fakeWx) UndoCodeAudit(context.Context, string) error {
	f.undoCalls++
	return f.undoErr
}

func (f *fakeWx) GetLatestAuditStatus(context.Context, string) (*wxopen.AuditStatus, error) {
	f.latestCalls++
	return f.latestAudit, f.latestErr
}

func (f *fakeWx) Release(ctx context.Context, _ string) error {
	if f.releaseHook != nil {
		f.releaseHook(ctx)
	}
	f.releaseCalls++
	return f.releaseErr
}

func (f *fakeWx) GetHistoryVersions(context.Context, string) ([]wxopen.HistoryVersion, error) {
	return f.history, f.historyErr
}

func (f *fakeWx) RevertCodeRelease(_ context.Context, _, appVersion string) error {
	f.revertCalls++
	f.revertArg = appVersion
	return nil
}

func (f *fakeWx) BusinessDomains(_ context.Context, token string) (*wxopen.BusinessDomainSettings, error) {
	return f.businessRead(token)
}

func (f *fakeWx) ChangeBusinessDomains(_ context.Context, token, action string, domains []string) error {
	return f.businessWrite(token, action, domains)
}

func (f *fakeWx) ModifyDomain(_ context.Context, _, action string, domains wxopen.Domains) (*wxopen.Domains, error) {
	if action != "get" {
		f.domainWrite = domains
	}
	if f.domainErr != nil {
		return nil, f.domainErr
	}
	if f.domains != nil {
		return f.domains, nil
	}
	return &wxopen.Domains{}, nil
}

func (f *fakeWx) GetEffectiveDomain(context.Context, string) (*wxopen.Domains, error) {
	if f.effectiveErr != nil {
		return nil, f.effectiveErr
	}
	return &wxopen.Domains{RequestDomain: []string{"https://live.example.com"}}, nil
}

func (f *fakeWx) GetPrivacySettingForVersion(context.Context, string, int) (*wxopen.PrivacySetting, error) {
	f.privacyReads++
	if f.setPrivacyIn != nil && f.readbackErr != nil {
		return nil, f.readbackErr
	}
	if f.privacy != nil {
		return f.privacy, nil
	}
	return &wxopen.PrivacySetting{}, nil
}

func (f *fakeWx) UploadPrivacyFile(context.Context, string, string, io.Reader) (string, error) {
	return "file-1", nil
}

func (f *fakeWx) SetPrivacySetting(
	_ context.Context, _ string, _ wxopen.PrivacyOwnerSetting, items []wxopen.PrivacySettingItem, sdkPrivacy json.RawMessage,
) error {
	f.setPrivacyIn = items
	f.setPrivacySDK = sdkPrivacy
	return nil
}

// newService 组装一个默认可用的 Service：小程序账号、令牌可取。
func newService(t *testing.T, wx *fakeWx, versions *fakeVersions) *mpdev.Service {
	t.Helper()
	return mpdev.NewService(mpdev.Deps{
		Wx:             wx,
		ComponentToken: fakeToken{value: "comp-token"},
		AuthToken:      fakeAuthToken{value: "auth-token"},
		Versions:       versions,
		Profiles:       &fakeProfiles{accountType: 2},
		Logger:         discardLogger(),
	})
}

func mustErrIs(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
}

func (f *fakeVersions) ByAuditID(_ context.Context, appID string, id int64) (*mpversion.Version, error) {
	for _, v := range f.rows {
		if v.AuthorizerAppID == appID && v.AuditID == id {
			return v, nil
		}
	}
	return nil, mpversion.ErrNotFound
}

func (f *fakeVersions) FinishAudit(ctx context.Context, v *mpversion.Version) (bool, error) {
	if v.Stage == mpversion.StageAuditOK {
		for _, r := range f.rows {
			if r.AuthorizerAppID == v.AuthorizerAppID && r.Stage == mpversion.StageAuditOK && r.ID != v.ID {
				r.Stage = mpversion.StageAuditExpired
			}
		}
	}
	return true, f.Update(ctx, v)
}

func (f *fakeVersions) MarkReleased(ctx context.Context, v *mpversion.Version, note string) error {
	if err := f.Update(ctx, v); err != nil {
		return err
	}
	for _, r := range f.rows {
		if r.ID != v.ID && r.AuthorizerAppID == v.AuthorizerAppID && r.Stage == mpversion.StageReleased {
			r.Stage = mpversion.StageSuperseded
			r.Note = note
		}
	}
	return nil
}

func (*fakeWx) Categories(ctx context.Context, appID string) (*wxopen.CategoryList, error) {
	return &wxopen.CategoryList{}, nil
}

func (*fakeWx) CategoryOptions(ctx context.Context, appID string) ([]wxopen.CategoryOption, error) {
	return nil, nil
}

func (*fakeWx) AuditCategories(ctx context.Context, appID string) ([]wxopen.AuditCategory, error) {
	return nil, nil
}

func (*fakeWx) ChangeCategory(ctx context.Context, appID, action string, in wxopen.CategoryInput) error {
	return nil
}

func (*fakeWx) UploadCategoryFile(ctx context.Context, appID, name string, file io.Reader) (string, error) {
	return "temp", nil
}

func (f *fakeWx) ModifyComponentDomains(_ context.Context, token, kind, action string, d []string, both bool) (*wxopen.ComponentDomains, error) {
	return f.componentDomain(token, kind, action, d, both)
}
func (*fakeWx) DomainConfirmFile(context.Context, string) (*wxopen.DomainFile, error) {
	return &wxopen.DomainFile{FileName: "check.txt", FileContent: "secret"}, nil
}
