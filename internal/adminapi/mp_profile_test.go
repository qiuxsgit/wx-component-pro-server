package adminapi_test

import (
	"bytes"
	"context"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
	"github.com/gin-gonic/gin"
	"image"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

type profileActions struct {
	adminapi.MPProfileService
	signature  string
	searchable bool
}

func (p *profileActions) SetMPSearchable(_ context.Context, _ string, searchable bool) error {
	p.searchable = searchable
	return nil
}
func (p *profileActions) SetMPSignature(_ context.Context, _ string, signature string) error {
	p.signature = signature
	return nil
}

func TestProfileWrites(t *testing.T) {
	actions := &profileActions{searchable: true}
	r := mpRouterWith(t, &fakeMPDev{MPProfileService: actions})
	for path, body := range map[string]string{"signature": `{"signature":"  一二三四  "}`, "search": `{"searchable":false}`} {
		e := decode(t, doAuthed(r, "POST", "/api/admin/v1/authorizers/"+mpAppID+"/basic-info/"+path, body))
		if e.Code != 200 {
			t.Errorf("%s: %d", path, e.Code)
		}
	}
	if actions.searchable || actions.signature != "一二三四" {
		t.Fatal(actions)
	}
}

func TestProfileRoutes(t *testing.T) {
	var api adminapi.API
	routes := api.TenantAuthorizers().Routes("read", nil)
	found := 0
	for _, r := range routes {
		if !strings.HasPrefix(r.Path, "/basic-info") {
			continue
		}
		found++
		want := tenantperm.Key("mp.profile.manage")
		if r.Method == "GET" {
			want = "read"
		}
		if r.Permission != want {
			t.Errorf("%s %s permission %s", r.Method, r.Path, r.Permission)
		}
	}
	if found != 7 {
		t.Fatal(found)
	}
	r := mpRouterWith(t, &fakeMPDev{})
	for path, body := range map[string]string{"signature": `{"signature":"hi"}`, "search": `{}`, "check-name": `{"nick_name":"小程序"}`} {
		e := decode(t, doAuthed(r, "POST", "/api/admin/v1/authorizers/"+mpAppID+"/basic-info/"+path, body))
		if e.Code != 400 {
			t.Errorf("%s: %d", path, e.Code)
		}
	}
}

func (p *profileActions) SetMPAvatar(_ context.Context, _ string, img mpdev.ProfileImage) error {
	p.signature = img.Name
	return nil
}
func (p *profileActions) SetMPName(_ context.Context, _, nick, proof string, imgs []mpdev.ProfileImage) (*mpdev.NameResult, error) {
	p.signature = nick + proof + imgs[0].Name
	return &mpdev.NameResult{Pending: true}, nil
}
func TestProfileMedia(t *testing.T) {
	var pic bytes.Buffer
	if err := png.Encode(&pic, image.NewRGBA(image.Rect(0, 0, 3, 3))); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path, key string
		data      []byte
		extra     int
		want      string
	}{
		{"avatar", "file", pic.Bytes(), 0, "image.png"},
		{"oa/basic-info/avatar", "file", pic.Bytes(), 0, "oa:image.png"},
		{"oa/basic-info/avatar", "file", append(pic.Bytes(), make([]byte, 2<<20)...), 0, ""},
		{"avatar", "file", []byte("not an image"), 0, ""},
		{"avatar", "file", append(pic.Bytes(), make([]byte, 2<<20)...), 0, ""},
		{"name", "license", pic.Bytes(), 5, "新名称licenseimage.png"},
		{"name", "id_card", pic.Bytes(), 6, ""},
		{"name", "extra", pic.Bytes(), 0, ""},
	} {
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		if err := form.WriteField("nick_name", "新名称"); err != nil {
			t.Fatal(err)
		}
		for i := 0; i <= tc.extra; i++ {
			key := tc.key
			if i > 0 {
				key = "extra"
			}
			part, err := form.CreateFormFile(key, "personal-name.png")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = part.Write(tc.data); err != nil {
				t.Fatal(err)
			}
		}
		if err := form.Close(); err != nil {
			t.Fatal(err)
		}
		route := tc.path
		if !strings.HasPrefix(route, "oa/") {
			route = "basic-info/" + route
		}
		req := httptest.NewRequest(http.MethodPost, "/api/admin/v1/authorizers/"+mpAppID+"/"+route, &body)
		req.Header.Set("Content-Type", form.FormDataContentType())
		req.AddCookie(&http.Cookie{Name: adminsession.CookieAdmin, Value: testAdminSessionID})
		w := httptest.NewRecorder()
		actions := &profileActions{}
		mpRouterWith(t, &fakeMPDev{MPProfileService: actions}).ServeHTTP(w, req)
		e := decode(t, w)
		if actions.signature != tc.want || tc.want == "" && e.Code != 400 || tc.want != "" && e.Code != 200 {
			t.Errorf("%s: got %q %d", tc.path, actions.signature, e.Code)
		}
	}
}

func (p *profileActions) SetOAAvatar(_ context.Context, _ string, img mpdev.ProfileImage, canWrite func() bool) error {
	if !canWrite() {
		return mpdev.ErrOAProfileWriteDenied
	}
	p.signature = "oa:" + img.Name
	return nil
}
func (p *profileActions) SetOASignature(_ context.Context, _ string, s string, canWrite func() bool) error {
	if !canWrite() {
		return mpdev.ErrOAProfileWriteDenied
	}
	if s == "额度耗尽" {
		return &wxopen.APIError{ErrCode: 53200}
	}
	p.signature = s
	return nil
}
func (p *profileActions) OABasicInfo(context.Context, string) (*wxopen.MPBasicInfo, error) {
	return &wxopen.MPBasicInfo{Nickname: "已授权公众号"}, nil
}

func TestOAProfileRoutes(t *testing.T) {
	a := &profileActions{}
	r := mpRouterWith(t, &fakeMPDev{MPProfileService: a})
	base := "/api/admin/v1/authorizers/" + mpAppID + "/oa/basic-info"
	if w := doAuthed(r, "GET", base, ""); !strings.Contains(w.Body.String(), "已授权公众号") {
		t.Fatal(w.Body)
	}
	for _, tc := range []struct {
		value string
		code  int
	}{
		{"三字呀abc", 400}, {strings.Repeat("中", 121), 400}, {strings.Repeat("中", 120), 200}, {"  日常购物  ", 200},
	} {
		e := decode(t, doAuthed(r, "POST", base+"/signature", `{"signature":"`+tc.value+`"}`))
		if e.Code != tc.code {
			t.Fatalf("%s: %+v", tc.value, e)
		}
	}
	e := decode(t, doAuthed(r, "POST", base+"/signature", `{"signature":"额度耗尽"}`))
	if !strings.Contains(e.Message, "次数已用完") || a.signature != "日常购物" {
		t.Fatal(e, a)
	}
}

func TestOAProfileScope(t *testing.T) {
	a := &profileActions{}
	api := adminapi.New(adminapi.Deps{Registry: &fakeRegistry{initialized: true, mpdev: &fakeMPDev{MPProfileService: a}}})
	checked := false
	h := api.TenantAuthorizers().WithWriteChecks(func(c *gin.Context) bool { checked = true; c.Status(403); return false }, nil)
	r := gin.New()
	found := 0
	for _, route := range h.Routes("member", nil) {
		if strings.HasPrefix(route.Path, "/oa/basic-info") {
			found++
			r.Handle(route.Method, "/:appid"+route.Path, route.Handler)
		}
	}
	if found != 3 {
		t.Fatal(found)
	}
	for _, header := range []bool{false, true} {
		req := httptest.NewRequest("POST", "/wx/oa/basic-info/signature", strings.NewReader(`{"signature":"四个汉字"}`))
		if header {
			req.Header.Set("X-Workspace-Request", "1")
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if checked != header || a.signature != "" || header && w.Code != 403 || !header && decode(t, w).Code != 400 {
			t.Fatal(header, checked, a, w.Body)
		}
	}
}
