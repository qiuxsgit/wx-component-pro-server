package wxopen_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func TestMPBasicInvalidStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"errcode":0}`) }))
	defer srv.Close()
	c := wxopen.NewClient(wxopen.WithBaseURL(srv.URL))
	if _, err := c.MPSearchable(t.Context(), "tok"); err == nil {
		t.Fatal("未返回搜索状态不能当成可搜索")
	}
}

func TestMPBasicInfoAndSearch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("access_token") != "tok" {
			t.Error("missing token")
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /cgi-bin/account/getaccountbasicinfo":
			_, _ = io.WriteString(w, `{"appid":"wx","account_type":3,"nickname":"茶","credential":"private","principal_type":0,"signature_info":{"signature":"简介","modify_quota":0}}`)
		case "GET /wxa/getwxasearchstatus":
			_, _ = io.WriteString(w, `{"status":0}`)
		case "POST /wxa/changewxasearchstatus":
			var body map[string]int
			if json.NewDecoder(r.Body).Decode(&body) != nil || body["status"] != 1 {
				t.Error("expected 1 to hide")
			}
			_, _ = io.WriteString(w, `{"errcode":0}`)
		case "POST /cgi-bin/wxverify/checkwxverifynickname":
			var in map[string]string
			if json.NewDecoder(r.Body).Decode(&in) != nil || in["nick_name"] != "山屿" {
				t.Error("missing nickname")
			}
			_, _ = io.WriteString(w, `{"hit_condition":true,"wording":"需证明"}`)
		case "POST /cgi-bin/account/modifysignature":
			_, _ = io.WriteString(w, `{"errcode":53200}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()
	c := wxopen.NewClient(wxopen.WithBaseURL(srv.URL))
	ctx := t.Context()
	if result, err := c.CheckMPName(ctx, "tok", "山屿"); err != nil || result.Hit == nil || !*result.Hit || result.Wording != "需证明" {
		t.Fatal(result, err)
	}
	p, err := c.MPBasicInfo(ctx, "tok")
	b, _ := json.Marshal(p)
	if err != nil || p.Nickname != "茶" || strings.Contains(string(b), "private") || !strings.Contains(string(b), `"modify_quota":0`) {
		t.Fatal(string(b), err)
	}
	if ok, err := c.MPSearchable(ctx, "tok"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if err := c.SetMPSearchable(ctx, "tok", false); err != nil {
		t.Fatal(err)
	}
	if err := c.SetMPSignature(ctx, "tok", "茶叶购买"); err == nil {
		t.Fatal("lost quota error")
	}
}

func TestMPBasicNameAndAvatar(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Query().Get("access_token") != "tok" {
			t.Error("unexpected request")
		}
		body := map[string]any{}
		decoder := json.NewDecoder(r.Body)
		decoder.UseNumber()
		if err := decoder.Decode(&body); err != nil {
			t.Error(err)
		}
		switch r.URL.Path {
		case "/wxa/setnickname":
			if body["nick_name"] != "山屿" || body["license"] != "cert" || body["naming_other_stuff_1"] != "other" {
				t.Error(body)
			}
			_, _ = io.WriteString(w, `{"audit_id":9007199254740993,"wording":"名称审核"}`)
		case "/wxa/api_wxa_querynickname":
			if body["audit_id"] != json.Number("9007199254740993") {
				t.Error(body)
			}
			_, _ = io.WriteString(w, `{"audit_stat":2,"nickname":"山屿","fail_reason":"请补件"}`)
		case "/cgi-bin/account/modifyheadimage":
			if body["head_img_media_id"] != "photo" || body["x1"] != "0" || body["y2"] != "1" {
				t.Error(body)
			}
			_, _ = io.WriteString(w, `{"errcode":0}`)
		default:
			t.Error(r.URL.Path)
		}
	}))
	defer srv.Close()
	c := wxopen.NewClient(wxopen.WithBaseURL(srv.URL))
	ctx := t.Context()
	out, err := c.SetMPName(ctx, "tok", "山屿", "license", []string{"cert", "other"})
	if err != nil || out.AuditID != 9007199254740993 {
		t.Fatal(out, err)
	}
	a, err := c.MPNameStatus(ctx, "tok", out.AuditID)
	if err != nil || a.Status != 2 || a.Reason != "请补件" {
		t.Fatal(a, err)
	}
	if err = c.SetMPAvatar(ctx, "tok", "photo"); err != nil {
		t.Fatal(err)
	}
}

func TestMPProfileRejectsMissingReceipt(t *testing.T) {
	for _, body := range []string{"", "<html>error</html>", "{}", "null"} {
		t.Run(body, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }))
			defer srv.Close()
			c := wxopen.NewClient(wxopen.WithBaseURL(srv.URL))
			ctx := t.Context()
			_, rename := c.SetMPName(ctx, "tok", "山屿", "license", []string{"media"})
			_, check := c.CheckMPName(ctx, "tok", "山屿")
			for key, err := range map[string]error{"name": rename, "check": check, "signature": c.SetMPSignature(ctx, "tok", "茶叶购买"), "avatar": c.SetMPAvatar(ctx, "tok", "media"), "search": c.SetMPSearchable(ctx, "tok", true)} {
				if err == nil {
					t.Errorf("%s reported success", key)
				}
			}
		})
	}
}
