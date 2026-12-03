package userapi

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

type scopeData struct {
	ManagementStore
	role              tenantperm.Role
	status            tenant.Status
	owner             int64
	assigned, granted bool
	calls             []string
}

func (f *scopeData) Get(_ context.Context, id int64) (*tenant.Tenant, error) {
	f.calls = append(f.calls, "tenant")
	if id != 1 {
		return nil, tenant.ErrNotFound
	}
	return &tenant.Tenant{ID: id, Status: f.status}, nil
}

func (f *scopeData) GetMember(context.Context, int64, int64) (*tenant.Member, error) {
	f.calls = append(f.calls, "member")
	if f.role == 0 {
		return nil, tenant.ErrNotMember
	}
	return &tenant.Member{Role: f.role}, nil
}

func (f *scopeData) TenantOf(context.Context, string) (*int64, error) {
	f.calls = append(f.calls, "owner")
	return &f.owner, nil
}

func (f *scopeData) HasMemberAuthorizer(context.Context, int64, int64, string) (bool, error) {
	f.calls = append(f.calls, "assignment")
	return f.assigned, nil
}

func (f *scopeData) HasPermission(context.Context, int64, tenantperm.Role, tenantperm.Key) (bool, error) {
	f.calls = append(f.calls, "permission")
	return f.granted, nil
}

type memoryLog struct {
	LogStore
	rows []oplog.Record
}

func (l *memoryLog) Append(_ context.Context, r oplog.Record) error {
	l.rows = append(l.rows, r)
	return nil
}

func TestAccessMatrix(t *testing.T) {
	f := &scopeData{}
	logs := &memoryLog{}
	a := New(Deps{Management: f, Ownership: f, Oplog: logs})
	r := gin.New()
	g := r.Group("", func(c *gin.Context) { c.Set(userKey, &account.Account{ID: 5, Phone: phone}) })
	a.Register(g)
	keys := []tenantperm.Key{PermMember, PermOwner, PermCustom}
	for _, p := range tenantperm.Catalog() {
		keys = append(keys, p.Key)
	}
	for _, key := range keys {
		a.reg(g, "POST", "/tenants/:tid/authorizers/:appid/check/"+string(key), key, "check", httpx.NoData)
	}
	// 使用注册表中的原路径与权限；终点仅报告已通过，使矩阵可以遍历所有写操作。
	check := gin.New()
	probe := check.Group("", func(c *gin.Context) { c.Set(userKey, &account.Account{ID: 5, Phone: phone}) })
	probeAPI := New(a.deps)
	for _, s := range a.routes {
		if strings.Contains(s.Path, ":tid") {
			probeAPI.reg(probe, s.Method, s.Path, s.Perm, s.Action, httpx.NoData)
		}
	}
	for _, s := range probeAPI.routes {
		if !strings.Contains(s.Path, ":tid") {
			continue
		}
		path := strings.NewReplacer(":tid", "1", ":appid", "wx", ":id", "1", ":account_id", "2", ":role", "user").Replace(s.Path)
		app := strings.Contains(s.Path, ":appid")
		for _, role := range []tenantperm.Role{tenantperm.RoleOwner, tenantperm.RoleAdmin, tenantperm.RoleUser} {
			for _, owner := range []int64{1, 2} {
				for _, assigned := range []bool{true, false} {
					for _, granted := range []bool{true, false} {
						f.role, f.status, f.owner, f.assigned, f.granted = role, tenant.StatusActive, owner, assigned, granted
						f.calls = nil
						logs.rows = nil
						want := 0
						calls := []string{"tenant", "member"}
						if app {
							calls = append(calls, "owner")
							if owner != 1 {
								want = 40401
							} else if role == tenantperm.RoleUser {
								calls = append(calls, "assignment")
								if !assigned {
									want = 40401
								}
							}
						}
						if want == 0 && role != tenantperm.RoleOwner {
							switch s.Perm {
							case PermOwner:
								want = 40301
							case PermMember, PermCustom:
							default:
								calls = append(calls, "permission")
								if !granted {
									want = 40301
								}
							}
						}
						w := httptest.NewRecorder()
						check.ServeHTTP(w, httptest.NewRequest(s.Method, path, nil))
						var res response
						if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || res.SubCode != want || !slices.Equal(f.calls, calls) {
							t.Fatalf("%s %s role=%v owner=%d assigned=%t granted=%t got %+v calls %v want %d calls %v", s.Method, s.Path, role, owner, assigned, granted, res, f.calls, want, calls)
						}
						if s.Method == "GET" {
							if len(logs.rows) != 0 {
								t.Fatal("read was audited")
							}
							continue
						}
						if len(logs.rows) != 1 {
							t.Fatalf("missing audit %s", s.Path)
						}
						rec := logs.rows[0]
						if rec.Target.TenantID == nil || *rec.Target.TenantID != 1 || (rec.Target.AppID == "wx") != (app && owner == 1) || rec.Actor.Name != account.MaskPhone(phone) || rec.ErrorCode != want || rec.Action != s.Action {
							t.Fatalf("%s audit %+v", s.Path, rec)
						}
					}
				}
			}
		}
	}
}

func TestScopeBeforeMembershipAndStatus(t *testing.T) {
	f := &scopeData{status: tenant.StatusDisabled}
	logs := &memoryLog{}
	a := New(Deps{Management: f, Ownership: f, Oplog: logs})
	r := gin.New()
	g := r.Group("", func(c *gin.Context) { c.Set(userKey, &account.Account{ID: 5, Phone: phone}) })
	a.reg(g, "POST", "/tenants/:tid/authorizers/:appid", PermOwner, "probe", httpx.NoData)
	for _, tc := range []struct {
		id     string
		role   tenantperm.Role
		sub    int
		calls  []string
		target bool
	}{
		{"bad", 0, 40401, nil, false}, {"2", 0, 40401, []string{"tenant"}, false}, {"1", 0, 40401, []string{"tenant", "member"}, false}, {"1", tenantperm.RoleUser, 40302, []string{"tenant", "member"}, true},
	} {
		f.role = tc.role
		f.calls = nil
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("POST", "/tenants/"+tc.id+"/authorizers/wx", nil))
		var res response
		if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || res.SubCode != tc.sub || !slices.Equal(f.calls, tc.calls) {
			t.Fatalf("%+v => %+v %v", tc, res, f.calls)
		}
		rec := logs.rows[len(logs.rows)-1]
		if (rec.Target.TenantID != nil) != tc.target || rec.Target.AppID != "" {
			t.Fatalf("%+v target %+v", tc, rec.Target)
		}
	}
}
