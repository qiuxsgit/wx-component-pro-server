package account_test

import (
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
)

func TestValidPhone(t *testing.T) {
	for phone, want := range map[string]bool{
		"13800000000":    true,
		"19912345678":    true,
		"12800000000":    false, // 第二位只能 3-9
		"1380000000":     false, // 10 位
		"138000000000":   false, // 12 位
		"+8613800000000": false, // 不接受国家码，入库前不做格式变换
		"1380000000a":    false,
		"":               false,
	} {
		if got := account.ValidPhone(phone); got != want {
			t.Errorf("ValidPhone(%q) = %v, want %v", phone, got, want)
		}
	}
}

func TestMaskPhone(t *testing.T) {
	if got := account.MaskPhone("13812345678"); got != "138****5678" {
		t.Errorf("MaskPhone() = %q", got)
	}
	// 不合法的输入不做假设，整串打码，绝不原样返回。
	if got := account.MaskPhone("abc"); got != "****" {
		t.Errorf("MaskPhone(非法) = %q, want ****", got)
	}
}

func TestHasPassword(t *testing.T) {
	if (&account.Account{}).HasPassword() {
		t.Error("空 hash 应视为没设过密码")
	}
	if !(&account.Account{PasswordHash: "$2a$12$x"}).HasPassword() {
		t.Error("非空 hash 应视为设过密码")
	}
}
