//go:build integration

package userapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
)

func TestMemberManagementThroughAPI(t *testing.T) {
	db := testdb.Open(t)
	ctx := context.Background()
	ids := testdb.IDGen(t, db, "tenant", "account", "tenant_member", "tenant_role_permission", "tenant_invitation", "operation_log")
	accounts := account.NewRepository(db, ids)
	tenants := tenant.NewRepository(db, ids)
	logs := oplog.NewRepository(db, ids)
	sessions := usersession.NewStore(cache.NewLocal())
	f := fixture{router: gin.New()}
	New(Deps{Accounts: accounts, Tenants: tenants, Management: tenants, Oplog: logs, Settings: platformsetting.NewRepository(db, nil), Sessions: sessions}).Register(f.router.Group("/api/v1"))
	login := func(phone string) (int64, *http.Cookie) {
		t.Helper()
		u, _, err := accounts.GetOrCreateByPhone(ctx, phone)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			testdb.Exec(t, db, "DELETE FROM operation_log WHERE actor_type=2 AND actor_id=?", u.ID)
			testdb.Exec(t, db, "DELETE FROM account WHERE id=?", u.ID)
		})
		sid, err := sessions.Create(ctx, u.ID, u.SessionVersion, "")
		if err != nil {
			t.Fatal(err)
		}
		return u.ID, &http.Cookie{Name: usersession.CookieName, Value: sid}
	}
	_, owner := login("19900310001")
	const teamPhone = "19900310002"
	aid, admin := login(teamPhone)
	request := func(cookie *http.Cookie, method, path, body string, want int) json.RawMessage {
		t.Helper()
		res, _ := f.request(t, method, path, body, cookie)
		if res.Code != want && (res.SubCode != want || res.Code != want/100) {
			t.Fatalf("%s %s got %+v want %d", method, path, res, want)
		}
		return res.Data
	}
	var tn tenantItem
	if err := json.Unmarshal(request(owner, "POST", "/tenants", `{"name":"p3-test"}`, 201), &tn); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, table := range []string{"tenant_member", "tenant_role_permission", "tenant_invitation"} {
			testdb.Exec(t, db, "DELETE FROM "+table+" WHERE tenant_id=?", tn.ID)
		}
		testdb.Exec(t, db, "DELETE FROM tenant WHERE id=?", tn.ID)
	})
	path := "/tenants/" + tn.ID
	request(owner, "POST", path+"/leave", "", 40903)
	request(owner, "PUT", path+"/roles/user/permissions", `{"permissions":["member.manage"]}`, 40004)
	request(owner, "PUT", path+"/roles/owner/permissions", `{"permissions":[]}`, 40000)
	request(owner, "POST", path+"/invitations", `{"role":"user","phone":"19900310001"}`, 40905)
	invitation := `{"role":"admin","phone":"19900310002","password":"raw-sensitive"}`
	var inv struct {
		ID    string
		Phone string
	}
	if err := json.Unmarshal(request(owner, "POST", path+"/invitations", invitation, 201), &inv); err != nil || inv.Phone != account.MaskPhone(teamPhone) {
		t.Fatalf("invitation %+v %v", inv, err)
	}
	request(owner, "POST", path+"/invitations", invitation, 40906)
	accept := "/invitations/" + inv.ID + "/accept"
	request(owner, "POST", accept, "", 40401)
	request(admin, "POST", accept, "", 200)
	request(admin, "POST", accept, "", 40904)
	member := path + "/members/" + strconv.FormatInt(aid, 10)
	request(admin, "POST", path+"/invitations", `{"role":"admin","phone":"19900310003"}`, 40301)
	request(admin, "DELETE", member, "", 40301)
	request(admin, "PATCH", member, `{"role":"user"}`, 40301)
	request(admin, "PATCH", path, `{"name":"renamed"}`, 200)
	request(owner, "PUT", path+"/roles/admin/permissions", `{"permissions":["mp.audit","mp.code.commit"]}`, 200)
	request(admin, "PATCH", path, `{"name":"denied"}`, 40301)
	var detail struct{ Permissions []tenantperm.Key }
	if err := json.Unmarshal(request(admin, "GET", path, "", 200), &detail); err != nil || len(detail.Permissions) != 2 || detail.Permissions[0] != tenantperm.MPCodeCommit {
		t.Fatalf("permissions: %+v %v", detail, err)
	}
	data := request(owner, "GET", path+"/members", "", 200)
	if strings.Contains(string(data), teamPhone) || !strings.Contains(string(data), account.MaskPhone(teamPhone)) {
		t.Fatalf("members: %s", data)
	}
	// 收件人第二次确认邀请得到 40904，审计仍归本租户。错误收件人的探测不会进入本页。
	data = request(owner, "GET", path+"/oplog?actor_type=2&limit=200&offset=0", "", 200)
	var page struct {
		Items []struct {
			Action string
			Code   int `json:"error_code"`
		}
		Total int
	}
	if err := json.Unmarshal(data, &page); err != nil || page.Total != len(page.Items) || strings.Contains(string(data), teamPhone) || strings.Contains(string(data), "raw-sensitive") {
		t.Fatalf("audit: %s %v", data, err)
	}
	seen := map[int]bool{}
	for _, item := range page.Items {
		if item.Action == oplog.ActionInvitationAccept {
			seen[item.Code] = true
		}
	}
	if !seen[40904] || !seen[0] || seen[40401] {
		t.Fatalf("invitation accept audit: %v", seen)
	}
	request(owner, "GET", path+"/oplog?limit=-1", "", 40000)
	request(owner, "POST", path+"/transfer", `{"account_id":"`+strconv.FormatInt(aid, 10)+`"}`, 200)
	request(owner, "DELETE", path, "", 40301)
	request(admin, "DELETE", path, "", 200)
	request(admin, "GET", path, "", 40401)
}
