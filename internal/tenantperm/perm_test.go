package tenantperm_test

import (
	"errors"
	"reflect"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

func TestCatalogInvariants(t *testing.T) {
	for _, key := range []tenantperm.Key{"mp.domain", "mp.privacy"} {
		if _, ok := tenantperm.Lookup(key); ok {
			t.Errorf("tenant catalog still exposes %s", key)
		}
	}
	seen := map[tenantperm.Key]bool{}
	for _, p := range tenantperm.Catalog() {
		if seen[p.Key] {
			t.Errorf("权限点 %s 重复", p.Key)
		}
		seen[p.Key] = true
		if p.Name == "" {
			t.Errorf("权限点 %s 缺名称", p.Key)
		}
		if p.Ceiling != tenantperm.RoleAdmin && p.Ceiling != tenantperm.RoleUser {
			t.Errorf("权限点 %s 的授予上限 %v 只能是 admin 或 user", p.Key, p.Ceiling)
		}
		// 默认值不能越过上限：否则建租户写入的默认权限本身就是非法配置。
		if p.DefaultUser && p.Ceiling != tenantperm.RoleUser {
			t.Errorf("权限点 %s 默认给 user，但上限是 %v", p.Key, p.Ceiling)
		}
	}
	if len(seen) != 46 {
		t.Errorf("清单有 %d 项，want 46", len(seen))
	}
}

func TestGrantable(t *testing.T) {
	cases := []struct {
		key  tenantperm.Key
		role tenantperm.Role
		want bool
	}{
		{tenantperm.MemberManage, tenantperm.RoleAdmin, true},
		{tenantperm.MemberManage, tenantperm.RoleUser, false}, // user 不能拿到管人的权限
		{tenantperm.MemberAssign, tenantperm.RoleUser, false},
		{tenantperm.AuthorizerAuthorize, tenantperm.RoleUser, false},
		{tenantperm.MPUsersView, tenantperm.RoleUser, true},
		{tenantperm.MPRelease, tenantperm.RoleUser, true},
		{"mp.registration.manage", tenantperm.RoleAdmin, true},
		{"mp.registration.manage", tenantperm.RoleUser, false},
		{"mp.profile.manage", tenantperm.RoleUser, true},
		{"oa.profile.manage", tenantperm.RoleUser, true},
		{"mp.privacy.manage", tenantperm.RoleUser, true},
		{"callback.view", tenantperm.RoleUser, false},
		{"callback.replay", tenantperm.RoleAdmin, false},
		{tenantperm.MPRelease, tenantperm.RoleOwner, false}, // owner 不走配置
		{tenantperm.Key("no.such"), tenantperm.RoleAdmin, false},
	}
	for _, tc := range cases {
		if got := tenantperm.Grantable(tc.key, tc.role); got != tc.want {
			t.Errorf("Grantable(%s, %v) = %v, want %v", tc.key, tc.role, got, tc.want)
		}
	}
}

func TestDefaults(t *testing.T) {
	if p, ok := tenantperm.Lookup("mp.registration.manage"); !ok || p.DefaultAdmin || p.DefaultUser {
		t.Fatal(p)
	}
	if p, ok := tenantperm.Lookup("oa.profile.manage"); !ok || !p.DefaultAdmin || p.DefaultUser {
		t.Fatal(p)
	}
	if got := tenantperm.Defaults(tenantperm.RoleAdmin); len(got) != 21 {
		t.Errorf("admin 默认 %d 项，want 21", len(got))
	}
	want := []tenantperm.Key{tenantperm.MPCodeCommit, tenantperm.MPAudit}
	if got := tenantperm.Defaults(tenantperm.RoleUser); !reflect.DeepEqual(got, want) {
		t.Errorf("user 默认 = %v, want %v", got, want)
	}
	if got := tenantperm.Defaults(tenantperm.RoleOwner); got != nil {
		t.Errorf("owner 默认 = %v, want nil（owner 不落行）", got)
	}
}

func TestNormalize(t *testing.T) {
	got, err := tenantperm.Normalize(tenantperm.RoleUser,
		[]tenantperm.Key{tenantperm.MPRelease, tenantperm.MPCodeCommit, tenantperm.MPRelease})
	if err != nil {
		t.Fatalf("Normalize() error = %v", err)
	}
	// 去重，并按清单顺序排列（mp.code.commit 在 mp.release 之前）。
	want := []tenantperm.Key{tenantperm.MPCodeCommit, tenantperm.MPRelease}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Normalize() = %v, want %v", got, want)
	}

	if got, err := tenantperm.Normalize(tenantperm.RoleAdmin, nil); err != nil || len(got) != 0 {
		t.Errorf("空清单 = %v, %v；want 空且无错（表示收回全部可配置权限）", got, err)
	}

	errCases := []struct {
		name string
		role tenantperm.Role
		keys []tenantperm.Key
		want error
	}{
		{"owner 不可配置", tenantperm.RoleOwner, nil, tenantperm.ErrRoleNotConfigurable},
		{"未知 key", tenantperm.RoleAdmin, []tenantperm.Key{"no.such"}, tenantperm.ErrUnknownKey},
		{"超出上限", tenantperm.RoleUser, []tenantperm.Key{tenantperm.MPAudit, tenantperm.MemberManage}, tenantperm.ErrNotGrantable},
	}
	for _, tc := range errCases {
		if _, err := tenantperm.Normalize(tc.role, tc.keys); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
}

func TestNormalizeIgnoresRetiredPermissions(t *testing.T) {
	for _, role := range []tenantperm.Role{tenantperm.RoleAdmin, tenantperm.RoleUser} {
		got, err := tenantperm.Normalize(role, []tenantperm.Key{
			"callback.view", tenantperm.MPAudit, "callback.replay", tenantperm.MPDomain, tenantperm.MPPrivacy,
		})
		if err != nil || !reflect.DeepEqual(got, []tenantperm.Key{tenantperm.MPAudit}) {
			t.Errorf("Normalize(%v) = %v, %v, want [mp.audit]", role, got, err)
		}
	}
}

func TestParseRole(t *testing.T) {
	for s, want := range map[string]tenantperm.Role{
		"owner": tenantperm.RoleOwner, "admin": tenantperm.RoleAdmin, "user": tenantperm.RoleUser,
	} {
		if got, ok := tenantperm.ParseRole(s); !ok || got != want || got.String() != s {
			t.Errorf("ParseRole(%q) = %v, %v", s, got, ok)
		}
	}
	if _, ok := tenantperm.ParseRole("Admin"); ok {
		t.Error("ParseRole 只认小写")
	}
}

func TestOfficialAccountPermissions(t *testing.T) {
	for _, key := range []tenantperm.Key{"oa.menu.manage", "oa.menu.publish", "oa.reply.manage"} {
		p, ok := tenantperm.Lookup(key)
		if !ok || p.Ceiling != tenantperm.RoleUser || !p.DefaultAdmin || p.DefaultUser {
			t.Errorf("unexpected permission %s: %+v", key, p)
		}
	}
}

func TestAccessKeyPermission(t *testing.T) {
	p, ok := tenantperm.Lookup("access_key.manage")
	if !ok || p.Ceiling != tenantperm.RoleAdmin || p.DefaultAdmin || p.DefaultUser {
		t.Fatal("access keys must require explicit owner delegation to admins")
	}
}

func TestOAOptInPermissions(t *testing.T) {
	for _, key := range []tenantperm.Key{"oa.mass.send", "oa.publish.delete", "oa.fans.view", "oa.fans.manage", "oa.analytics.view"} {
		p, ok := tenantperm.Lookup(key)
		if !ok || p.DefaultAdmin || p.DefaultUser || !tenantperm.Grantable(key, tenantperm.RoleAdmin) || !tenantperm.Grantable(key, tenantperm.RoleUser) {
			t.Errorf("expected opt-in for both roles: %s", key)
		}
	}
}

func TestFilingPermissions(t *testing.T) {
	for _, key := range []tenantperm.Key{tenantperm.MPFilingManage, tenantperm.MPMaterialView, tenantperm.MPMaterialDelete} {
		p, ok := tenantperm.Lookup(key)
		if !ok || p.DefaultAdmin || p.DefaultUser || !tenantperm.Grantable(key, tenantperm.RoleAdmin) || tenantperm.Grantable(key, tenantperm.RoleUser) != (key != tenantperm.MPMaterialDelete) {
			t.Errorf("unexpected opt-in permission %+v", p)
		}
	}
	both := []tenantperm.Key{tenantperm.MPMaterialView, tenantperm.MPMaterialDelete}
	if _, err := tenantperm.Normalize(tenantperm.RoleAdmin, both); err != nil {
		t.Fatal(err)
	}
	if _, err := tenantperm.Normalize(tenantperm.RoleUser, both); !errors.Is(err, tenantperm.ErrNotGrantable) {
		t.Fatalf("user can delete: %v", err)
	}
	if _, err := tenantperm.Normalize(tenantperm.RoleAdmin, both[1:]); !errors.Is(err, tenantperm.ErrNotGrantable) {
		t.Fatalf("delete without view: %v", err)
	}
}

func TestMessageGrants(t *testing.T) {
	for _, k := range []tenantperm.Key{"mp.subscribe.manage", "mp.subscribe.send", "oa.subscribe.manage", "oa.subscribe.send", "oa.template.manage", "oa.template.send"} {
		p, ok := tenantperm.Lookup(k)
		if !ok || p.DefaultAdmin || p.DefaultUser {
			t.Errorf("expected owner-only default %s", k)
		}
		for _, role := range []tenantperm.Role{tenantperm.RoleAdmin, tenantperm.RoleUser} {
			got, err := tenantperm.Normalize(role, []tenantperm.Key{k})
			if err != nil || len(got) != 1 || got[0] != k {
				t.Errorf("independent grant %s to %v: %v", k, role, err)
			}
		}
	}
}

func TestMiniLinkPermission(t *testing.T) {
	p, ok := tenantperm.Lookup("oa.miniprogram.manage")
	if !ok || !p.DefaultAdmin || p.DefaultUser || !tenantperm.Grantable(p.Key, tenantperm.RoleUser) {
		t.Fatal("小程序关联管理需可分配且仅管理员默认开启")
	}
}
