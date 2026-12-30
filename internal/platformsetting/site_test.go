package platformsetting

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/filestorage"
)

func TestSiteFilingPartialUpdate(t *testing.T) {
	var site SiteSettings
	name := "平台"
	if err := (SiteUpdate{PlatformName: &name}).applyFiling(&site); err != nil {
		t.Fatalf("旧版保存不应要求填备案: %v", err)
	}
	icp, empty := " 示例编号 ", " "
	if err := (SiteUpdate{ICPNumber: &icp, ICPURL: &empty, PoliceURL: &empty}).applyFiling(&site); err != nil {
		t.Fatal(err)
	}
	if site.ICPNumber != "示例编号" || site.ICPURL != "https://beian.miit.gov.cn/" || site.PoliceURL != "https://beian.mps.gov.cn/#/query/webSearch" || site.PoliceNumber != "" {
		t.Fatalf("备案初始值 = %+v", site)
	}
	link := "https://example.com/p?q=ok#/query/webSearch?code=123"
	police, file := "示例公安编号", "3"
	if err := (SiteUpdate{PoliceURL: &link, PoliceNumber: &police, PoliceIconFileID: &file}).applyFiling(&site); err != nil {
		t.Fatal(err)
	}
	if site.PoliceURL != link || site.PoliceIconFileID != file || site.ICPNumber != "示例编号" {
		t.Fatalf("部分更新丢失字段: %+v", site)
	}
	blank := ""
	for _, change := range []SiteUpdate{{ICPNumber: &empty}, {PoliceNumber: &blank}, {PoliceIconFileID: &blank}} {
		current := site
		if err := change.applyFiling(&current); !errors.Is(err, ErrInvalid) {
			t.Errorf("accepted incomplete filing: %+v, %v", change, err)
		}
	}
	if err := (SiteUpdate{PoliceNumber: &blank, PoliceIconFileID: &blank}).applyFiling(&site); err != nil || site.PoliceNumber != "" || site.PoliceIconFileID != "" || site.PoliceURL != link {
		t.Fatalf("清除公安备案: %+v, %v", site, err)
	}
}

func TestSiteFilingRejectsInvalidLinks(t *testing.T) {
	for _, input := range []string{"javascript:alert(1)", "//example.org", "https://", "https://:443", "http://example.org", "https://user:pass@example.org", "https://example.org:99999", "https://example.org/a b", "https://example.org\\evil"} {
		for _, change := range []SiteUpdate{{ICPURL: &input}, {PoliceURL: &input}} {
			current := SiteSettings{PublicSite: PublicSite{ICPNumber: "示例编号"}}
			if err := change.applyFiling(&current); !errors.Is(err, ErrInvalid) {
				t.Errorf("accepted invalid filing URL %q: %v", input, err)
			}
		}
	}
}

func TestCaseOrderIncludesEachRecordExactlyOnce(t *testing.T) {
	current := []int64{34, 1, 91}
	for _, tc := range []struct {
		ids   []int64
		valid bool
	}{
		{[]int64{1, 91, 34}, true}, {current, true}, {[]int64{34, 1}, false},
		{[]int64{34, 1, 1}, false}, {[]int64{34, 1, 91, 2}, false}, {[]int64{34, 1, 99}, false},
	} {
		if validCaseOrder(current, tc.ids) != tc.valid {
			t.Errorf("order = %v", tc.ids)
		}
	}
}

func TestCaseReuseIsBoundToRecordAndPurpose(t *testing.T) {
	one, two := SiteImage{FileID: "1"}, SiteImage{FileID: "2"}
	prev := SiteCase{ID: 3, Published: true, Screenshots: []SiteImage{one, two}, QRCode: SiteImage{FileID: "4"}}
	item := SiteCase{ID: 3, Name: " 示例 ", Label: " 标签 ", Description: " 说明 ", Screenshots: []SiteImage{{FileID: "2"}, {FileID: "1"}}, QRCode: SiteImage{FileID: "4"}}
	if err := item.prepare(prev); err != nil {
		t.Fatal(err)
	}
	if item.Name != "示例" || item.Label != "标签" || item.Description != "说明" || !item.Published || !slices.Equal(item.Screenshots, []SiteImage{two, one}) || item.QRCode != prev.QRCode {
		t.Fatalf("编辑没有保持顺序、来源或上架状态: %+v", item)
	}
	for _, rewrite := range []func(*SiteCase){
		func(s *SiteCase) { s.Name = " " }, func(s *SiteCase) { s.Description = "" }, func(s *SiteCase) { s.Screenshots = nil },
		func(s *SiteCase) { s.Screenshots = []SiteImage{{FileID: "4"}} }, func(s *SiteCase) { s.Screenshots = []SiteImage{{FileID: "8"}} },
		func(s *SiteCase) { s.QRCode = SiteImage{FileID: "2"} },
	} {
		input := item
		rewrite(&input)
		if err := input.prepare(prev); !errors.Is(err, ErrInvalid) {
			t.Errorf("accepted invalid item: %+v", input)
		}
	}
	one.Verified = true
	input := SiteCase{Name: "新增", Description: "说明", Published: true, Screenshots: []SiteImage{one}}
	if err := input.prepare(SiteCase{}); err != nil || input.Published {
		t.Fatalf("新建没有下架: %+v, %v", input, err)
	}
	input.Screenshots[0].Verified = false
	if err := input.prepare(SiteCase{}); !errors.Is(err, ErrInvalid) {
		t.Fatal("新建接受了无凭证图片")
	}
}

type fixtureImages struct{}

func (fixtureImages) URL(_ context.Context, id int64, _ string, _ filestorage.ReadUse) (string, error) {
	if id != 123 {
		return "", filestorage.ErrInvalid
	}
	return "https://files.example.com/image.png", nil
}

func TestPublicCasesFilterInvalidSourcesAndPrivateFields(t *testing.T) {
	valid := SiteImage{FileID: "123"}
	stale := SiteImage{FileID: "456"}
	items := []SiteCase{
		{ID: 1001, Name: "草稿", Screenshots: []SiteImage{valid}},
		{ID: 1002, Name: "已失效", Published: true, Screenshots: []SiteImage{stale}},
		{ID: 1003, Name: "可见", Published: true, Screenshots: []SiteImage{stale, valid}, QRCode: stale},
		{ID: 1004, Name: "扫码", Published: true, Screenshots: []SiteImage{valid}, QRCode: valid},
	}
	got := publicCases(t.Context(), items, fixtureImages{})
	if len(got) != 2 || got[0].Name != "可见" || len(got[0].Screenshots) != 1 || !strings.HasPrefix(got[0].Screenshots[0], "https://files.example.com/") || got[0].QRCodeURL != nil || got[1].QRCodeURL == nil {
		t.Fatalf("cases = %+v", got)
	}
	body, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"id"`, "file_id", "upload_ticket", "origin", "published", "草稿", "已失效"} {
		if strings.Contains(string(body), key) {
			t.Fatalf("公开案例包含 %q: %s", key, body)
		}
	}
}

// 模拟站点没有品牌图、只有一条上架案例的情况，核对默认查询是否带上当前存储来源。
type siteReadDB struct {
	driver.Conn
	appID, secret, imageOrigin string
	configErr                  error
}

func (d *siteReadDB) Connect(context.Context) (driver.Conn, error) { return d, nil }
func (d *siteReadDB) Driver() driver.Driver                        { return nil }
func (d *siteReadDB) Close() error                                 { return nil }

func (d *siteReadDB) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	switch {
	case strings.Contains(q, "FROM platform_setting"):
		return &siteReadRows{{"", "", "https://api.example.com", "", "平台", "", "", "", "", "示例备案", "", "", "", "", true}}, nil
	case strings.Contains(q, "FROM storage_config"):
		if d.configErr != nil {
			return nil, d.configErr
		}
		cfg, _ := json.Marshal(filestorage.Config{URL: "https://gfs.example.com", AppID: d.appID})
		return &siteReadRows{{"gfs", cfg, d.secret}}, nil
	case strings.Contains(q, "EXISTS") && strings.Contains(q, "public_site_case"):
		match := len(args) == 0 || args[0].Value == d.imageOrigin
		return &siteReadRows{{match}}, nil
	default:
		return nil, errors.New("默认站点请求不得加载案例列表")
	}
}

type siteReadRows [][]driver.Value

func (rows *siteReadRows) Columns() []string { return make([]string, len((*rows)[0])) }
func (rows *siteReadRows) Close() error      { return nil }
func (rows *siteReadRows) Next(dst []driver.Value) error {
	if len(*rows) == 0 {
		return io.EOF
	}
	copy(dst, (*rows)[0])
	*rows = (*rows)[1:]
	return nil
}

func TestSiteHasCasesRequiresCurrentGFSOrigin(t *testing.T) {
	box, err := secretbox.New(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	source := &siteReadDB{appID: "app"}
	db := sql.OpenDB(source)
	t.Cleanup(func() { _ = db.Close() })
	repo := NewRepository(db, box)
	secret, err := box.Seal("fixture")
	if err != nil {
		t.Fatal(err)
	}
	source.secret = secret
	client, err := repo.Storage(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	source.imageOrigin = client.Origin()
	for _, tc := range []struct {
		name, appID, secret string
		configErr           error
		visible             bool
	}{
		{"当前来源", "app", secret, nil, true},
		{"切换应用", "other", secret, nil, false},
		{"清空凭据", "app", "", nil, false},
		{"配置读取失败", "app", secret, errors.New("fixture failure"), false},
		{"恢复来源", "app", secret, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source.appID, source.secret, source.configErr = tc.appID, tc.secret, tc.configErr
			got, err := repo.PublicSite(t.Context())
			if err != nil || !got.ShowAgencyAds || got.IntegrationOrigin != "https://api.example.com" || got.PlatformName != "平台" || got.ICPNumber != "示例备案" || got.HasCases != tc.visible {
				t.Fatalf("站点信息 = %+v, %v", got, err)
			}
		})
	}
}
