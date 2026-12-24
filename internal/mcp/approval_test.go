package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"github.com/DATA-DOG/go-sqlmock"
)

func TestMaintenanceRequiresIndependentPermissions(t *testing.T) {
	expected := strings.Fields("refresh_component_token refresh_authorizer_token create_tenant update_tenant test_file_storage update_public_site restore_ai_prompt_version test_ai_agent replay_callback_event set_tenant_status change_authorizer_ownership adjust_tenant_credits reconcile_ai_usage update_system_setting")
	all := platformTools(nil, nil, nil, nil)
	for _, name := range expected {
		found := false
		for _, d := range all {
			if d.name != name {
				continue
			}
			found = true
			if d.allowed(originalGrants) || !validPermissions([]string{d.permission}) || !d.allowed([]string{d.permission}) {
				t.Errorf("wrong grant %s", name)
			}
			for _, other := range all {
				if other.name != name && other.allowed([]string{d.permission}) {
					t.Errorf("grant %s includes %s", name, other.name)
				}
			}
		}
		if !found {
			t.Errorf("missing tool %s", name)
		}
	}
}

func TestApprovalOneTimeAndBoundToIssuer(t *testing.T) {
	mc := cache.NewLocal()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // SQL mock.
	var tool toolDefinition
	for _, d := range approvalTools(mc) {
		if d.name == "set_tenant_status" {
			tool = d
		}
	}
	ctx := context.WithValue(t.Context(), identityKey{}, TokenIdentity{OwnerID: 7, TokenID: "11", Version: 4, Permissions: []string{tool.permission}})
	for _, bad := range []string{`{"tenant_id":"123","status":1,"reason":"test","confirmed":true}`, `{"tenant_id":"123","status":2,"reason":"test"}`, `{"tenant_id":"123","status":0}`} {
		if _, err := tool.run(ctx, json.RawMessage(bad), nil); !errors.Is(err, errInvalidArguments) {
			t.Fatalf("accepted %s", bad)
		}
	}
	data, err := tool.run(ctx, json.RawMessage(`{"tenant_id":"123","status":0,"reason":"test"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	id := data.(map[string]any)["confirmation_id"].(string)
	if _, err := ReadApproval(ctx, db, mc, 99, id); !errors.Is(err, ErrTokenChanged) {
		t.Fatalf("other owner %v", err)
	}
	for _, version := range []int64{5, 4} {
		mock.ExpectQuery("SELECT t.ver FROM mcp_tokens t JOIN admin_user .*JOIN mcp_function_grant .*g.permission_key=").WithArgs("platform", tool.name, "11", int64(7), sqlmock.AnyArg()).WillReturnRows(sqlmock.NewRows([]string{"ver"}).AddRow(version))
		item, err := ReadApproval(ctx, db, mc, 7, id)
		if version == 5 {
			if !errors.Is(err, ErrTokenChanged) {
				t.Fatalf("changed version %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := item.Consume(ctx, mc); err != nil {
			t.Fatal(err)
		}
		if err := item.Consume(ctx, mc); !errors.Is(err, ErrTokenChanged) {
			t.Fatalf("replayed %v", err)
		}
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestApprovalRejectsUnknownSettingAndMissingGrant(t *testing.T) {
	mc := cache.NewLocal()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // SQL mock.
	for _, tool := range approvalTools(mc) {
		if tool.name != "update_system_setting" {
			continue
		}
		ctx := context.WithValue(t.Context(), identityKey{}, TokenIdentity{OwnerID: 7, TokenID: "11", Version: 4, Permissions: []string{tool.permission}})
		for _, key := range []string{"component_secret", "gfs_secret", "PLATFORM_BASE_URL", "platform_base_url "} {
			raw, err := json.Marshal(map[string]string{"key": key, "value": "x", "remark": "abc", "reason": "example"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tool.run(ctx, raw, nil); !errors.Is(err, errInvalidArguments) {
				t.Errorf("accepted setting %q", key)
			}
		}
		data, err := tool.run(ctx, json.RawMessage(`{"key":"platform_name","value":"demo","remark":"test","reason":"example"}`), nil)
		if err != nil {
			t.Fatal(err)
		}
		id := data.(map[string]any)["confirmation_id"].(string)
		mock.ExpectQuery("SELECT t.ver FROM mcp_tokens .*JOIN mcp_function_grant").WithArgs("platform", tool.name, "11", int64(7), sqlmock.AnyArg()).WillReturnRows(sqlmock.NewRows([]string{"ver"}))
		if _, err := ReadApproval(ctx, db, mc, 7, id); !errors.Is(err, ErrTokenChanged) {
			t.Fatal("withdrawn grant accepted", err)
		}
		mock.ExpectQuery("SELECT t.ver FROM mcp_tokens .*t.revoked_at IS NULL").WillReturnRows(sqlmock.NewRows([]string{"ver"}))
		if _, err := ReadApproval(ctx, db, mc, 7, id); !errors.Is(err, ErrTokenChanged) {
			t.Fatal("revoked grant accepted", err)
		}
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
