package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
)

func TestLegacyKeyRules(t *testing.T) {
	for mask := range 32 {
		cfg := tenant.AccessKeyConfig{
			AllowCode2Session: mask&1 != 0, AllowUnionID: mask&2 != 0, AllowSubscribeSend: mask&4 != 0,
			AllowOASubscribeSend: mask&8 != 0, AllowOATemplateSend: mask&16 != 0,
		}
		for _, typ := range []int8{0, 1, 2} {
			mp, oa := typ == 2, typ == 1
			got := tenant.LegacyKeyRules(cfg, typ)
			for action, want := range map[tenant.KeyAction]bool{
				tenant.KeyGetAccessToken: true, tenant.KeyMessageTarget: mp,
				tenant.KeyCode2Session: mp && mask&1 != 0, tenant.KeyGetUnionID: mask&2 != 0,
				tenant.KeySendSubscribeMessage:      mp && mask&4 != 0,
				tenant.KeySendSubscribeNotification: oa && mask&8 != 0,
				tenant.KeySendTemplateMessage:       oa && mask&16 != 0,
			} {
				if got[action] != want {
					t.Errorf("mask %05b type %d %s = %v, want %v", mask, typ, action, got[action], want)
				}
			}
		}
	}
}

func TestKeyPolicyActivation(t *testing.T) {
	files, err := filepath.Glob("../../sqls/release/v*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range append(files, "../../sqls/develop/develop.sql") {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(raw, []byte("CREATE TABLE IF NOT EXISTS access_key_policy_state (")) {
			if !activateKeyPolicies(raw) {
				t.Fatalf("%s: policy schema and activation must ship together", file)
			}
			return
		}
	}
	t.Fatal("missing access key policy schema")
}
