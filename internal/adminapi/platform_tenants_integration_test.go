//go:build integration

package adminapi_test

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/filestorage"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/middleware"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/router"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/sms"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/userapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
)

func TestPlatformTenantOperations(t *testing.T) {
	ctx := context.Background()
	db := testdb.Open(t)
	addr := os.Getenv("WXC_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("需要 WXC_TEST_REDIS_ADDR")
	}
	mc := &cleanupCache{Cache: cache.NewRedis(addr, "", 0)}
	ids := testdb.IDGen(t, db, "tenant", "tenant_member", "tenant_role_permission", "account", "admin_user", "operation_log", "authorizer", "public_site_case", "storage_file")
	tenants, accounts := tenant.NewRepository(db, ids), account.NewRepository(db, ids)
	box, err := secretbox.New(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	settings := platformsetting.NewRepositoryWithIDs(db, box, ids)
	settings.Files = filestorage.New(db, box, ids, mc)
	profiles := authorizer.NewRepository(db, ids)
	prev, err := settings.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := settings.Update(ctx, *prev); err != nil {
			t.Error(err)
		}
	})
	users := adminuser.NewRepository(db, ids)
	admin, err := users.Create(ctx, "p5-tenant-operator", "unused")
	if err != nil {
		t.Fatal(err)
	}
	const phone, maskedPhone = "19958000001", "199****0001"
	t.Cleanup(func() {
		for _, table := range []string{"tenant_member", "tenant_role_permission"} {
			testdb.Exec(t, db, "DELETE FROM "+table+" WHERE tenant_id IN (SELECT id FROM tenant WHERE name LIKE 'p5-operations-%')")
		}
		testdb.Exec(t, db, "DELETE FROM authorizer WHERE appid IN ('p5ops-visible','p5ops-other')")
		testdb.Exec(t, db, "DELETE FROM tenant WHERE name LIKE 'p5-operations-%'")
		testdb.Exec(t, db, "DELETE FROM account WHERE phone=?", phone)
		testdb.Exec(t, db, "DELETE FROM operation_log WHERE actor_type=1 AND actor_id=? AND actor_name=?", admin.ID, admin.Username)
		testdb.Exec(t, db, "DELETE FROM admin_user WHERE id=?", admin.ID)
	})
	sessions := usersession.NewStore(mc)
	as := adminsession.NewStore(cache.NewLocal(), "test:p5:op:", time.Minute)
	id, err := as.CreateAdmin(ctx, admin.ID, admin.SessionVersion)
	if err != nil {
		t.Fatal(err)
	}
	cookie := &http.Cookie{Name: adminsession.CookieAdmin, Value: id}
	r := gin.New()
	r.Use(middleware.RequestID())
	adminapi.New(adminapi.Deps{Users: users, AdminSession: as, Registry: &fakeRegistry{initialized: true}, Logger: slog.Default(), MC: mc,
		Accounts: accounts, Tenants: tenants, Settings: settings, SMSProviders: sms.NewProviderStore(db, box), Profiles: profiles, UserSessions: sessions, Oplog: oplog.NewRepository(db, ids)}).Register(r.Group("/api/admin/v1"))
	userapi.New(userapi.Deps{Accounts: accounts, Tenants: tenants, Management: tenants, Sessions: sessions, Cache: mc}).Register(r.Group("/api/v1"))
	check := func(cookie *http.Cookie, method, path, body string, want int) json.RawMessage {
		t.Helper()
		w := doWithCookie(r, method, path, body, cookie)
		e := decode(t, w)
		if w.Code != 200 || (want < 1000 && e.Code != want) || (want >= 1000 && e.SubCode != want) {
			t.Fatalf("%s %s => %s, want %d", method, path, w.Body, want)
		}
		return e.Data
	}
	call := func(method, path, body string, want int) json.RawMessage {
		t.Helper()
		return check(cookie, method, "/api/admin/v1"+path, body, want)
	}
	t.Run("system settings", func(t *testing.T) {
		const path = "/platform/system-settings"
		for _, key := range []string{"tenant_quota_default", "sms_daily_limit"} {
			var value, remark string
			if err := db.QueryRow("SELECT config_value, remark FROM system_config WHERE config_key=?", key).Scan(&value, &remark); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				testdb.Exec(t, db, "UPDATE system_config SET config_value=?, remark=? WHERE config_key=?", value, remark, key)
			})
		}
		call("PATCH", path+"/sms_daily_limit", `{"value":"27","remark":"keep SMS remark"}`, 200)
		call("PATCH", path+"/tenant_quota_default", `{"value":"0","remark":""}`, 200)
		summary := decodeMap(t, call("GET", "/platform/settings", "", 200))
		if summary["tenant_quota_default"] != float64(0) || summary["sms_daily_limit"] != float64(27) {
			t.Fatalf("legacy summary = %v", summary)
		}
		call("PATCH", path+"/tenant_quota_default", `{"value":"1.5","remark":""}`, 400)
		call("PATCH", path+"/missing", `{"value":"0","remark":""}`, 404)

		call("PATCH", path+"/gfs_url", `{"value":"","remark":""}`, 404)
		call("PATCH", path+"/gfs_app_secret", `{"value":"ignored","remark":""}`, 404)
		raw := call("GET", path, "", 200)
		if strings.Contains(string(raw), "gfs_") {
			t.Fatal("系统设置仍在展示文件存储配置")
		}
		var list struct {
			Items []map[string]any `json:"items"`
		}
		if err := json.Unmarshal(raw, &list); err != nil || len(list.Items) < 7 {
			t.Fatalf("system settings GET response = %s (%v)", raw, err)
		}
		items := make(map[string]map[string]any, len(list.Items))
		for _, row := range list.Items {
			items[row["key"].(string)] = row
		}
		if row := items["sms_daily_limit"]; row["value"] != "27" || row["remark"] != "keep SMS remark" {
			t.Fatalf("editing tenant quota changed SMS row: %v", row)
		}
		var detail string
		err = db.QueryRow(`SELECT detail FROM operation_log WHERE actor_id=? AND actor_name=? AND action='platform.settings.update'
			AND JSON_UNQUOTE(JSON_EXTRACT(detail, '$.key'))='tenant_quota_default' ORDER BY created_at DESC LIMIT 1`, admin.ID, admin.Username).Scan(&detail)
		audit := decodeMap(t, json.RawMessage(detail))
		if err != nil || len(audit) != 1 || audit["key"] != "tenant_quota_default" {
			t.Fatalf("settings audit detail = %q, %v", detail, err)
		}
	})
	t.Run("public site URL", func(t *testing.T) {
		const path = "/platform/public-site"
		original, err := settings.ConsoleURL(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = settings.UpdateConsoleURL(ctx, original) })
		if denied := decode(t, do(r, "PUT", "/api/admin/v1"+path, `{"console_url":"https://console.example.com"}`)); denied.Code != 401 {
			t.Fatalf("anonymous update = %+v", denied)
		}
		const want = "https://console.example.com"
		if saved := decodeMap(t, call("PUT", path, `{"console_url":"https://Console.Example.com/"}`, 200)); saved["console_url"] != want {
			t.Fatal(saved)
		}
		for _, invalid := range []string{`{}`, `{"console_url":null}`, `{"console_url":"javascript:alert(1)"}`} {
			call("PUT", path, invalid, 400)
		}
		if current := decodeMap(t, call("GET", path, "", 200)); current["console_url"] != want {
			t.Fatal(current)
		}
		if cleared := decodeMap(t, call("PUT", path, `{"console_url":""}`, 200)); cleared["console_url"] != "" {
			t.Fatal(cleared)
		}
		var audits int
		if err := db.QueryRow("SELECT COUNT(*) FROM operation_log WHERE action=? AND actor_id=? AND result=1", oplog.ActionPublicSiteUpdate, admin.ID).Scan(&audits); err != nil || audits != 2 {
			t.Fatalf("public site audit records = %d, err = %v", audits, err)
		}
	})
	t.Run("public site icon upload", func(t *testing.T) {
		const path = "/platform/public-site"
		const gfsIconID = "9007199254740993"
		const gfsQRID = "9007199254740995"
		var qrPath atomic.Value
		qrPath.Store("wxcp-site-wechat/other/upload.png")
		var ticketPath atomic.Value
		ticketPath.Store("wxcp-site-icons/other/upload.png")
		gfsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasPrefix(r.URL.Path, "/v2/read/url/"):
				raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(r.URL.Path, "/v2/read/url/"))
				if err != nil {
					t.Error(err)
				}
				key := ticketPath.Load().(string)
				if strings.Contains(string(raw), gfsQRID) {
					key = qrPath.Load().(string)
				}
				_, _ = fmt.Fprintf(w, `{"code":0,"data":{"val":"https://test-bucket.oss.example.com/%s"}}`, key)
			case r.URL.Path == "/alioss/objects/"+gfsQRID+"/metadata":
				_, _ = fmt.Fprintf(w, `{"code":0,"data":{"fileId":%s,"fileSize":4096,"contentType":"image/jpeg","imageMetadata":{"imageWidth":32,"imageHeight":32,"format":"jpeg"}}}`, gfsQRID)
			case r.URL.Path == "/alioss/objects/"+gfsIconID+"/metadata":
				_, _ = fmt.Fprintf(w, `{"code":0,"data":{"fileId":%s,"fileSize":4096,"contentType":"image/png","imageMetadata":{"imageWidth":32,"imageHeight":32,"format":"png"}}}`, gfsIconID)
			default:
				t.Errorf("unexpected GFS request: %s", r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(gfsServer.Close)
		var originalFile, provider, encrypted string
		var raw []byte
		if err := db.QueryRow("SELECT public_site_icon_storage_id FROM platform_setting WHERE id=-1").Scan(&originalFile); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow("SELECT provider,config_json,secret_ciphertext FROM storage_config WHERE id=-1").Scan(&provider, &raw, &encrypted); err != nil {
			t.Fatal(err)
		}
		const storage = "/platform/file-storage"
		cfg := filestorage.Config{Provider: "gfs", URL: gfsServer.URL, AppID: "fixture-app", Secret: "fixture-app-secret"}
		t.Cleanup(func() {
			testdb.Exec(t, db, "UPDATE platform_setting SET public_site_icon_storage_id=? WHERE id=-1", originalFile)
			testdb.Exec(t, db, "UPDATE storage_config SET provider=?,config_json=?,secret_ciphertext=? WHERE id=-1", provider, raw, encrypted)
			testdb.Exec(t, db, "DELETE FROM storage_file WHERE storage_origin=?", cfg.Origin())
		})
		saveConfig := func(appID, secret string, want int) {
			input := cfg
			input.AppID, input.Secret = appID, secret
			body, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			result := call("PUT", storage, string(body), want)
			if want == 200 {
				if strings.Contains(string(result), cfg.Secret) || decodeMap(t, result)["configured"] != true {
					t.Fatal("unexpected storage config response")
				}
			}
		}
		saveConfig(cfg.AppID, cfg.Secret, 200)
		saveConfig(cfg.AppID, "", 200)
		saveConfig("other", "", 400)
		if strings.Contains(string(call("GET", storage, "", 200)), cfg.Secret) {
			t.Fatal("GET exposed a secret")
		}
		var data, credential string
		if err := db.QueryRow("SELECT config_json,secret_ciphertext FROM storage_config WHERE id=-1").Scan(&data, &credential); err != nil {
			t.Fatal(err)
		}
		plain, err := box.Open(credential)
		if err != nil || plain != cfg.Secret || strings.Contains(data, cfg.Secret) {
			t.Fatal("credential storage failure")
		}
		const testPath = storage + "/test"
		newConfig := fmt.Sprintf(`{"provider":"gfs","url":%q,"app_id":"unsaved","secret":"fixture-unsaved"}`, gfsServer.URL)
		form := decodeMap(t, call("POST", testPath, fmt.Sprintf(`{"config":%s,"request":{"size":4096,"name":"test.png","content_type":"image/png"}}`, newConfig), 200))
		testTicket := form["ticket"].(string)
		ticketPath.Store("wxcp-storage-test/" + testTicket + "-uuid.png")
		testResult := decodeMap(t, call("POST", testPath, fmt.Sprintf(`{"config":%s,"receipt":{"ticket":%q,"key":%q}}`, newConfig, testTicket, gfsIconID), 200))
		if !strings.HasPrefix(testResult["url"].(string), gfsServer.URL+"/v2/read/") || testResult["internal"] != false {
			t.Fatalf("测试连接未分别验证预览和内网读取")
		}
		if current := decodeMap(t, call("GET", storage, "", 200)); current["app_id"] != cfg.AppID {
			t.Fatal("测试覆盖了已保存的配置")
		}
		var count int
		testOrigin := filestorage.Config{Provider: "gfs", URL: gfsServer.URL, AppID: "unsaved"}.Origin()
		if err := db.QueryRow("SELECT COUNT(*) FROM storage_file WHERE storage_origin=?", testOrigin).Scan(&count); err != nil || count != 0 {
			t.Fatal("测试文件不应持久化", err)
		}
		var originalValue, originalRemark string
		if err := db.QueryRow("SELECT config_value, remark FROM system_config WHERE config_key='platform_name'").Scan(&originalValue, &originalRemark); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			testdb.Exec(t, db, "UPDATE system_config SET config_value=?, remark=? WHERE config_key='platform_name'", originalValue, originalRemark)
		})
		value := "开源站"
		if _, err := settings.UpdateSetting(ctx, "platform_name", &value, "fixture"); err != nil {
			t.Fatal(err)
		}
		if denied := decode(t, do(r, "POST", "/api/admin/v1"+path+"/upload-token", "")); denied.Code != 401 {
			t.Fatalf("anonymous upload token = %+v", denied)
		}
		token := func(purpose, format string) string {
			result := decodeMap(t, call("POST", path+"/upload-token?purpose="+purpose, fmt.Sprintf(`{"size":4096,"content_type":"image/%s","name":"test.png"}`, format), 200))
			ticket, ok := result["ticket"].(string)
			if !ok || ticket == "" || result["url"] != gfsServer.URL+"/v1/upload" {
				t.Fatalf("upload token = %v", result)
			}
			return ticket
		}
		confirm := func(purpose, ticket, key string, want int) string {
			result := call("POST", path+"/upload-confirm?purpose="+purpose, fmt.Sprintf(`{"ticket":%q,"key":%q}`, ticket, key), want)
			if want != 200 {
				return ""
			}
			return decodeMap(t, result)["file_id"].(string)
		}
		ticket := token("icon", "png")
		saveConfig("changed", cfg.Secret, 200)
		confirm("icon", ticket, gfsIconID, 400)
		saveConfig(cfg.AppID, cfg.Secret, 200)
		confirm("icon", ticket, gfsIconID, 400)
		ticketPath.Store("wxcp-site-icons/" + ticket + "-uuid.png")
		fid := confirm("icon", ticket, gfsIconID, 200)
		if fid == gfsIconID || confirm("icon", ticket, gfsIconID, 200) != fid {
			t.Fatal("统一文件 ID 错误或重复确认改变了文件 ID")
		}
		confirm("case_screenshot", ticket, gfsIconID, 400)
		body := fmt.Sprintf(`{"icon_file_id":%q,"icon_upload_ticket":%q}`, fid, ticket)
		call("PUT", path, `{"icon_file_id":"`+fid+`"}`, 400)
		call("PUT", path, fmt.Sprintf(`{"icon_file_id":%q,"icon_upload_ticket":%q}`, fid, strings.Repeat("A", 26)), 409)
		saved := decodeMap(t, call("PUT", path, body, 200))
		if saved["icon_file_id"] != fid || saved["icon_url"] == nil || saved["platform_name"] != "开源站" {
			t.Fatalf("saved site settings = %v", saved)
		}
		public := router.New(router.Deps{PublicSite: settings, Logger: slog.Default()})
		read := func() map[string]any {
			response := do(public, "GET", "/api/public/v1/site", "")
			if response.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("expected fresh brand configuration")
			}
			return decodeMap(t, decode(t, response).Data)
		}
		if got := read(); got["has_cases"] == nil || got["icon_file_id"] != nil || got["icon_url"] == nil || got["platform_name"] != "开源站" {
			t.Fatalf("public site configuration = %v", got)
		}
		var name, guide, file string
		if err := db.QueryRow("SELECT wechat_name,wechat_guide,wechat_qrcode_storage_id FROM platform_setting WHERE id=-1").Scan(&name, &guide, &file); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			testdb.Exec(t, db, "UPDATE platform_setting SET wechat_name=?,wechat_guide=?,wechat_qrcode_storage_id=? WHERE id=-1", name, guide, file)
		})
		call("PUT", path, fmt.Sprintf(`{"wechat_name":%q}`, strings.Repeat("名", 65)), 400)
		call("PUT", path, fmt.Sprintf(`{"wechat_guide":%q}`, strings.Repeat("文", 81)), 400)
		call("POST", path+"/upload-token?purpose=wechat_qrcode", `{"size":4096,"content_type":"image/gif","name":"test.gif"}`, 400)
		qrTicket := token("wechat_qrcode", "jpeg")
		confirm("wechat_qrcode", qrTicket, gfsQRID, 400)
		qrPath.Store("wxcp-site-wechat/" + qrTicket + "-uuid.jpg")
		qrID := confirm("wechat_qrcode", qrTicket, gfsQRID, 200)
		qrBody := func(key string) string {
			return fmt.Sprintf(`{"icon_file_id":%q,"icon_upload_ticket":%q,"wechat_name":" 示例 ","wechat_guide":" 扫码关注 ","wechat_qrcode_file_id":%q,"wechat_qrcode_upload_ticket":%q}`, fid, ticket, qrID, key)
		}
		call("PUT", path, `{"icon_file_id":"","wechat_qrcode_file_id":""}`, 200)
		call("PUT", path, qrBody(ticket), 409)

		if got := read(); got["icon_url"] != nil || got["wechat_qrcode_url"] != nil || got["wechat_name"] != name {
			t.Fatalf("partial update: %v", got)
		}

		both := decodeMap(t, call("PUT", path, qrBody(qrTicket), 200))
		if both["icon_file_id"] != fid || both["wechat_qrcode_file_id"] != qrID || both["wechat_name"] != "示例" {
			t.Fatalf("saved images: %v", both)
		}
		call("PUT", path, `{"wechat_name":" 新名称 "}`, 200)
		if got := read(); got["wechat_name"] != "新名称" || got["wechat_guide"] != "扫码关注" || got["wechat_qrcode_url"] == nil || got["icon_url"] == nil || got["wechat_qrcode_file_id"] != nil {
			t.Fatalf("public QR = %v", got)
		}
		t.Run("备案更新保留未传字段且图标须匹配用途", func(t *testing.T) {
			var icp, icpURL, police, policeURL, icon string
			if err := db.QueryRow(`SELECT icp_number,icp_url,police_number,police_url,police_icon_storage_id FROM platform_setting WHERE id=-1`).Scan(&icp, &icpURL, &police, &policeURL, &icon); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				testdb.Exec(t, db, `UPDATE platform_setting SET icp_number=?,icp_url=?,police_number=?,police_url=?,police_icon_storage_id=? WHERE id=-1`, icp, icpURL, police, policeURL, icon)
			})
			call("PUT", path, `{"icp_number":"示例编号","icp_url":"","police_number":"","police_icon_file_id":""}`, 200)
			call("PUT", path, `{"police_number":"公安示例"}`, 400)
			call("PUT", path, `{"icp_url":"http://example.org/"}`, 400)
			const link = "https://example.org/#/query?demo=1"
			save := func(token string, want int) json.RawMessage {
				return call("PUT", path, fmt.Sprintf(`{"police_number":"公安示例","police_url":%q,"police_icon_file_id":%q,"police_icon_upload_ticket":%q}`, link, fid, token), want)
			}
			save(ticket, 409)
			policeTicket := token("police_icon", "png")
			ticketPath.Store("wxcp-site-police/" + policeTicket + "-uuid.png")
			confirm("police_icon", policeTicket, gfsIconID, 200)
			if got := decodeMap(t, save(policeTicket, 200)); got["police_icon_file_id"] != fid || got["icp_url"] != "https://beian.miit.gov.cn/" {
				t.Fatal(got)
			}
			if got := read(); got["police_icon_file_id"] != nil || got["police_url"] != link || got["police_icon_url"] == nil || got["icp_number"] != "示例编号" {
				t.Fatal(got)
			}
			call("PUT", path, `{"police_number":"","police_icon_file_id":""}`, 200)
			if got := read(); got["police_icon_url"] != nil || got["police_number"] != "" || got["icp_number"] != "示例编号" {
				t.Fatal(got)
			}
		})
		t.Run("案例的上传、编辑、排序与公开范围", func(t *testing.T) {
			const cases = path + "/cases"
			var existing []string
			for _, value := range decodeMap(t, call("GET", cases, "", 200))["items"].([]any) {
				existing = append(existing, value.(map[string]any)["id"].(string))
			}
			readCases := func() string {
				t.Helper()
				w := do(public, "GET", "/api/public/v1/site?include=cases", "")
				body := string(decode(t, w).Data)
				for _, key := range []string{"file_id", "upload_ticket", "qrcode_origin", "published", `"id"`} {
					if strings.Contains(body, key) {
						t.Fatalf("公开响应包含 %s: %s", key, body)
					}
				}
				return body
			}
			shot, code := token("case_screenshot", "png"), token("case_qrcode", "jpeg")
			ticketPath.Store("wxcp-site-case-screenshots/" + shot + "-uuid.png")
			confirm("case_screenshot", shot, gfsIconID, 200)
			qrPath.Store("wxcp-site-case-qrcode/" + code + "-uuid.jpg")
			confirm("case_qrcode", code, gfsQRID, 200)
			create := func(name string) string {
				t.Helper()
				req := fmt.Sprintf(`{"name":%q,"description":"说明","screenshots":[{"file_id":%q,"upload_ticket":%q}],"qrcode":{"file_id":%q,"upload_ticket":%q}}`, name, fid, shot, qrID, code)
				saved := decodeMap(t, call("POST", cases, req, 200))
				id := saved["id"].(string)
				t.Cleanup(func() { testdb.Exec(t, db, `DELETE FROM public_site_case WHERE id=?`, id) })
				if saved["published"] != false || saved["qrcode"].(map[string]any)["file_id"] != qrID {
					t.Fatal(saved)
				}
				return id
			}
			first, second := create("示例案例甲"), create("示例案例乙")
			if got := readCases(); strings.Contains(got, "示例案例") {
				t.Fatal(got)
			}
			call("PUT", cases+"/"+first+"/published", `{"published":true}`, 200)
			edit := func(image string, want int) json.RawMessage {
				return call("PUT", cases+"/"+first, fmt.Sprintf(`{"name":"示例案例甲已改","description":"说明","screenshots":[{"file_id":%q}],"qrcode":{"file_id":%q}}`, image, qrID), want)
			}
			edit(qrID, 400)
			if edited := decodeMap(t, edit(fid, 200)); edited["published"] != true || edited["qrcode"] == nil {
				t.Fatal(edited)
			}
			if got := readCases(); !strings.Contains(got, "示例案例甲已改") || strings.Contains(got, "示例案例乙") {
				t.Fatal(got)
			}
			order := func(ids []string, want int) {
				body, err := json.Marshal(map[string][]string{"ids": ids})
				if err != nil {
					t.Fatal(err)
				}
				call("PUT", cases+"/order", string(body), want)
			}
			order(append(existing, first), 409)
			order(append(existing, first, first), 409)
			order(append(existing, second, first), 200)
			call("PUT", cases+"/"+second+"/published", `{"published":true}`, 200)
			if got := readCases(); strings.Index(got, "示例案例乙") < 0 || strings.Index(got, "示例案例乙") >= strings.Index(got, "示例案例甲已改") {
				t.Fatal(got)
			}
			call("PUT", cases+"/"+first+"/published", `{"published":false}`, 200)
			if got := readCases(); strings.Contains(got, "示例案例甲") {
				t.Fatal(got)
			}
			for _, tc := range []struct {
				appID   string
				visible bool
			}{{"other-gfs-app", false}, {"fixture-app", true}, {"another-app", false}, {"fixture-app", true}} {
				saveConfig(tc.appID, cfg.Secret, 200)
				got := read()
				if got["has_cases"] != tc.visible || got["cases"] != nil || strings.Contains(readCases(), "示例案例乙") != tc.visible {
					t.Fatalf("GFS %q 的案例状态不一致: %v", tc.appID, got)
				}
			}
			var audits int
			if err := db.QueryRow(`SELECT COUNT(*) FROM operation_log WHERE actor_id=? AND action LIKE 'platform.public_site.case.%' AND result=1`, admin.ID).Scan(&audits); err != nil || audits != 7 {
				t.Fatalf("case audits: %d, %v", audits, err)
			}
		})
		saveConfig("other-gfs-app", cfg.Secret, 200)
		if got := read(); got["icon_url"] != nil || got["wechat_qrcode_url"] != nil || got["platform_name"] != "开源站" {
			t.Fatalf("public site after GFS app change = %v", got)
		}
		qrCleared := decodeMap(t, call("PUT", path, `{"wechat_qrcode_file_id":""}`, 200))
		if qrCleared["wechat_qrcode_file_id"] != "" || qrCleared["wechat_name"] != "新名称" || qrCleared["icon_file_id"] != fid {
			t.Fatalf("clear QR = %v", qrCleared)
		}
		cleared := decodeMap(t, call("PUT", path, `{"icon_file_id":""}`, 200))
		if cleared["icon_file_id"] != "" || cleared["icon_url"] != nil || cleared["platform_name"] != "开源站" {
			t.Fatalf("cleared icon settings = %v", cleared)
		}
	})
	t.Run("SMS provider secrets", func(t *testing.T) {
		const path = "/platform/sms-providers"
		var original sql.NullString
		if err := db.QueryRow("SELECT sms_providers_enc FROM platform_setting WHERE id=-1").Scan(&original); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { testdb.Exec(t, db, "UPDATE platform_setting SET sms_providers_enc=? WHERE id=-1", original) })
		testdb.Exec(t, db, "UPDATE platform_setting SET sms_providers_enc=NULL WHERE id=-1")
		call("PUT", path, `{"providers":[{"provider":"aliyun","enabled":true}]}`, 400)
		call("PUT", path, `{"providers":[{"provider":"aliyun","enabled":true,"access_key_id":"fixture-ak-id","access_key_secret":"fixture-ak-secret","sign_name":"sign","template_code":"SMS_TEMPLATE"}]}`, 200)
		call("PUT", path, `{"providers":[{"provider":"aliyun","enabled":true,"access_key_secret":"","sign_name":"edited","template_code":"SMS_TEMPLATE"}]}`, 200)
		view := string(call("GET", path, "", 200))
		var stored, audit string
		if err := db.QueryRow("SELECT sms_providers_enc FROM platform_setting WHERE id=-1").Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow("SELECT detail FROM operation_log WHERE action=? AND actor_id=? AND result=1 ORDER BY id DESC LIMIT 1", oplog.ActionSMSProvidersUpdate, admin.ID).Scan(&audit); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(view+stored+audit, "fixture-ak") || !strings.Contains(view, `"access_key_secret_configured":true`) || !strings.Contains(audit, "access_key_secret_configured") {
			t.Fatal("credential disclosure or missing status")
		}
		plain, err := box.Open(stored)
		if err != nil || !strings.Contains(plain, "fixture-ak-id") || !strings.Contains(plain, "fixture-ak-secret") || !strings.Contains(plain, "edited") {
			t.Fatal("encrypted provider update lost credentials")
		}
	})
	// 额度为零也允许平台代建；无效设置不改变当前值。
	call("PUT", "/platform/settings", `{"tenant_quota_default":0,"sms_daily_limit":0}`, 200)
	settingsData := decodeMap(t, call("GET", "/platform/settings", "", 200))
	if settingsData["sms_daily_limit"] != float64(0) || settingsData["tenant_quota_default"] != float64(0) {
		t.Fatal(settingsData)
	}
	for _, bad := range []string{`{}`, `{"sms_daily_limit":1}`, `{"sms_daily_limit":null,"tenant_quota_default":0}`, `{"sms_daily_limit":1000001,"tenant_quota_default":0}`, `{"sms_daily_limit":1,"tenant_quota_default":-1}`} {
		call("PUT", "/platform/settings", bad, 400)
	}
	call("POST", "/tenants", `{"name":" ","owner_phone":"19958000001"}`, 400)
	if _, err := accounts.GetByPhone(ctx, phone); !errors.Is(err, account.ErrNotFound) {
		t.Fatalf("invalid name created account: %v", err)
	}
	call("POST", "/tenants", `{"name":"p5-operations-a","owner_phone":"invalid"}`, 400)
	create := func(suffix string) string {
		t.Helper()
		raw := call("POST", "/tenants", fmt.Sprintf(`{"name":%q,"owner_phone":%q}`, "p5-operations-"+suffix, phone), 201)
		item := decodeMap(t, raw)
		tid, ok := item["tenant_id"].(string)
		ownerID, hasOwner := item["owner_account_id"].(string)
		if !ok || tid == "" || !hasOwner || ownerID == "" || item["owner_phone"] != maskedPhone ||
			item["creator_account_id"] != nil || strings.Contains(string(raw), phone) {
			t.Fatal(item)
		}
		return tid
	}
	tid, other := create("first"), create("second")
	owner, err := accounts.GetByPhone(ctx, phone)
	if err != nil || owner.HasPassword() {
		t.Fatalf("owner %v err=%v", owner, err)
	}
	ownerID := strconv.FormatInt(owner.ID, 10)
	const nickname = "代建租户运营"
	if err := accounts.UpdateNickname(ctx, owner.ID, nickname); err != nil {
		t.Fatal(err)
	}
	var creators int
	if err := db.QueryRow("SELECT COUNT(*) FROM tenant WHERE creator_account_id=?", owner.ID).Scan(&creators); err != nil || creators != 0 {
		t.Fatalf("creators=%d err=%v", creators, err)
	}
	for appID, ownerTenant := range map[string]string{"p5ops-visible": tid, "p5ops-other": other} {
		if err := profiles.SetAuthStatus(ctx, appID, 1, time.Now()); err != nil {
			t.Fatal(err)
		}
		testdb.Exec(t, db, "UPDATE authorizer SET tenant_id=? WHERE appid=?", ownerTenant, appID)
	}
	page := call("GET", "/tenants?q="+phone+"&limit=1&offset=1", "", 200)
	list := decodeMap(t, page)
	if list["total"] != float64(2) || len(list["items"].([]any)) != 1 {
		t.Fatal(list)
	}
	listedTenant := list["items"].([]any)[0].(map[string]any)
	if listedTenant["owner_account_id"] != ownerID || listedTenant["owner_phone"] != maskedPhone || strings.Contains(string(page), phone) {
		t.Fatal(string(page))
	}
	path := "/tenants/" + tid
	if data := decodeMap(t, call("GET", path, "", 200)); data["developer_mode"] != false {
		t.Fatal(data)
	}
	for _, enabled := range []bool{true, false} {
		if result := call("PUT", path+"/developer-mode", fmt.Sprintf(`{"developer_mode":%t}`, enabled), 200); string(result) != "null" {
			t.Fatal(string(result))
		}
		if data := decodeMap(t, call("GET", path, "", 200)); data["developer_mode"] != enabled {
			t.Fatal(data)
		}
	}
	var changes int
	if err := db.QueryRow("SELECT COUNT(*) FROM operation_log WHERE actor_id=? AND tenant_id=? AND action=? AND result=1", admin.ID, tid, oplog.ActionPlatformTenantDeveloperMode).Scan(&changes); err != nil || changes != 2 {
		t.Fatalf("developer mode audits=%d err=%v", changes, err)
	}
	call("PATCH", path, `{"status":2}`, 400)
	var failed int
	if err := db.QueryRow("SELECT COUNT(*) FROM operation_log WHERE actor_type=1 AND actor_id=? AND tenant_id=? AND action=? AND result=0 AND error_code=40000", admin.ID, tid, oplog.ActionPlatformTenantStatus).Scan(&failed); err != nil || failed != 1 {
		t.Errorf("tenant status validation audits=%d, err=%v", failed, err)
	}
	if result := call("PATCH", path, `{"status":0}`, 200); string(result) != "null" {
		t.Fatalf("tenant PATCH data = %s, want null", result)
	}
	page = call("GET", "/tenants?q=operations-first&status=0", "", 200)
	list = decodeMap(t, page)
	if list["total"] != float64(1) || !strings.Contains(string(page), maskedPhone) || strings.Contains(string(page), phone) {
		t.Fatal(list)
	}
	call("GET", "/tenants?status=2", "", 400)
	raw := call("GET", path, "", 200)
	detail := decodeMap(t, raw)
	roles := detail["role_permissions"].(map[string]any)
	if len(detail["members"].([]any)) != 1 || !strings.Contains(string(raw), "p5ops-visible") || strings.Contains(string(raw), "p5ops-other") || len(roles["admin"].([]any)) != len(tenantperm.Defaults(tenantperm.RoleAdmin)) || len(roles["user"].([]any)) != len(tenantperm.Defaults(tenantperm.RoleUser)) {
		t.Fatal(detail)
	}
	member := detail["members"].([]any)[0].(map[string]any)
	if detail["owner_account_id"] != ownerID || detail["owner_phone"] != maskedPhone || member["account_id"] != ownerID ||
		member["phone"] != maskedPhone || strings.Contains(string(raw), phone) {
		t.Fatal(string(raw))
	}
	hash, err := adminuser.HashPassword("operations-password")
	if err != nil {
		t.Fatal(err)
	}
	if err := accounts.UpdatePassword(ctx, owner, hash); err != nil {
		t.Fatal(err)
	}
	loginBody := fmt.Sprintf(`{"phone":%q,"password":"operations-password"}`, phone)
	login := func() *http.Cookie {
		t.Helper()
		w := do(r, "POST", "/api/v1/auth/login/password", loginBody)
		if decode(t, w).Code != 200 {
			t.Fatal(w.Body)
		}
		cookie := findCookie(t, w, usersession.CookieName)
		t.Cleanup(func() {
			if err := sessions.Destroy(ctx, cookie.Value); err != nil {
				t.Error(err)
			}
		})
		return cookie
	}
	// 租户停用只关掉该租户的接口；账号会话与运营代操作仍然可用。
	old := login()
	check(old, "GET", "/api/v1"+path, "", 40302)
	check(old, "GET", "/api/v1/tenants", "", 200)
	call("PATCH", path, `{"status":1}`, 200)
	check(old, "GET", "/api/v1"+path, "", 200)
	page = call("GET", "/accounts?phone=1995800000&limit=1", "", 200)
	list = decodeMap(t, page)
	if list["total"] != float64(1) || strings.Contains(string(page), "hash") || strings.Contains(string(page), phone) {
		t.Fatal(list)
	}
	listedAccount := list["items"].([]any)[0].(map[string]any)
	if listedAccount["account_id"] != ownerID || listedAccount["phone"] != maskedPhone || listedAccount["nickname"] != nickname {
		t.Fatal(listedAccount)
	}
	call("GET", "/accounts?phone=%25", "", 400)
	ap := "/accounts/" + ownerID
	t.Run("ordinary admin can reveal an account phone after exactly one audit", func(t *testing.T) {
		check(cookie, "GET", "/api/admin/v1/platform/settings", "", 200)
		w := doWithCookie(r, http.MethodPost, "/api/admin/v1"+ap+"/phone", "", cookie)
		e := decode(t, w)
		if w.Code != 200 || e.Code != 200 || decodeMap(t, e.Data)["phone"] != phone || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("reveal response = HTTP %d %s, headers=%v", w.Code, w.Body, w.Header())
		}
		var total, matches int
		err := db.QueryRowContext(ctx, `SELECT COUNT(*), COUNT(CASE WHEN actor_type=? AND actor_id=? AND action=? AND result=?
			AND JSON_UNQUOTE(JSON_EXTRACT(detail,'$.account_id'))=? AND LOCATE(?, CAST(detail AS CHAR))=0 THEN 1 END)
			FROM operation_log WHERE request_id=?`, oplog.ActorPlatform, admin.ID, oplog.ActionPlatformAccountPhoneView, oplog.ResultSuccess,
			ownerID, phone, w.Header().Get(middleware.HeaderRequestID)).Scan(&total, &matches)
		if err != nil || total != 1 || matches != 1 {
			t.Fatalf("phone reveal audits = %d (matching %d), err=%v", total, matches, err)
		}

		w = doWithCookie(r, http.MethodPost, "/api/admin/v1/accounts/9223372036854775807/phone", "", cookie)
		assertSub(t, decode(t, w), 40401)
		err = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM operation_log WHERE request_id=?", w.Header().Get(middleware.HeaderRequestID)).Scan(&total)
		if err != nil || total != 0 {
			t.Fatalf("missing account produced %d audits, err=%v", total, err)
		}
	})
	call("PATCH", "/accounts/9223372036854775807", `{"status":0}`, 40401)
	call("PATCH", "/accounts/9223372036854775807", `{"tenant_quota":null}`, 40401)
	for _, bad := range []string{`{}`, `{"status":2}`, `{"status":null}`, `{"status":0,"tenant_quota":null}`, `{"tenant_quota":1001}`, `{"tenant_quota":-1}`, `{"tenant_quota":1,"extra":1}`} {
		call("PATCH", ap, bad, 400)
	}
	// 模拟 Redis 清理失败：恢复后拒绝旧会话，延迟清理只清空旧版索引。
	oldForCleanup := login()
	if result := call("PATCH", ap, `{"tenant_quota":0}`, 200); string(result) != "null" {
		t.Fatalf("account PATCH data = %s, want null", result)
	}
	call("PATCH", ap, `{"status":0}`, 200)
	index := mc.failedIndex
	if index == "" {
		t.Fatal("disable omitted Redis cleanup")
	}
	disabled, err := accounts.GetByID(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if disabled.TenantQuota == nil || *disabled.TenantQuota != 0 {
		t.Fatal("status modified quota")
	}
	assertSub(t, decode(t, do(r, "POST", "/api/v1/auth/login/password", loginBody)), 40303)
	call("PATCH", ap, `{"status":1}`, 200)
	check(old, "GET", "/api/v1/auth/me", "", 40101)
	fresh := login()
	if err := mc.Cache.DelIndex(ctx, index); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := mc.Get(ctx, "wxcp:usess:"+oldForCleanup.Value); err != nil || ok {
		t.Fatalf("old index cleanup: found=%v err=%v", ok, err)
	}
	check(fresh, "GET", "/api/v1/auth/me", "", 200)
	call("PATCH", ap, `{"status":1}`, 200)
	check(fresh, "GET", "/api/v1/auth/me", "", 200)
	call("PATCH", ap, `{"tenant_quota":null}`, 200)
	active, err := accounts.GetByID(ctx, owner.ID)
	if err != nil || active.TenantQuota != nil || active.Status != account.StatusActive {
		t.Fatalf("account quota clear err=%v", err)
	}
	// 密码验证通过后、Cookie 下发前发生停用和恢复。
	mc.afterIssue = func() {
		call("PATCH", ap, `{"status":0}`, 200)
		call("PATCH", ap, `{"status":1}`, 200)
	}
	w := do(r, "POST", "/api/v1/auth/login/password", loginBody)
	assertSub(t, decode(t, w), 40102)
	if len(w.Result().Cookies()) != 0 {
		t.Fatal("issued old session during concurrent status transition")
	}
	mc.afterIssue = nil
	var auditDetails string
	if err := db.QueryRow("SELECT detail FROM operation_log WHERE actor_type=1 AND actor_id=? AND actor_name=? AND action='platform.tenant.create' AND tenant_id=? AND result=1", admin.ID, admin.Username, tid).Scan(&auditDetails); err != nil || strings.Contains(auditDetails, phone) || !strings.Contains(auditDetails, account.MaskPhone(phone)) {
		t.Fatalf("audit=%s err=%v", auditDetails, err)
	}
	testdb.Exec(t, db, "UPDATE tenant SET status=2 WHERE id=?", tid)
	call("PATCH", path, `{"status":1}`, 40401)
	call("GET", path, "", 40401)
	list = decodeMap(t, call("GET", "/tenants?q=operations-first", "", 200))
	if list["total"] != float64(0) {
		t.Fatal(list)
	}
}
