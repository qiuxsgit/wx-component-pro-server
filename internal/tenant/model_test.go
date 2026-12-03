package tenant_test

import (
	"errors"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
)

func TestNormalizeName(t *testing.T) {
	if got, err := tenant.NormalizeName("  华翠科技  "); err != nil || got != "华翠科技" {
		t.Errorf("NormalizeName() = %q, %v", got, err)
	}
	// 按字符数算：64 个汉字合法（VARCHAR(64) 按字符计），65 个不合法。
	if _, err := tenant.NormalizeName(strings.Repeat("翠", 64)); err != nil {
		t.Errorf("64 个汉字 err = %v, want nil", err)
	}
	for _, bad := range []string{"", "   ", strings.Repeat("翠", 65)} {
		if _, err := tenant.NormalizeName(bad); !errors.Is(err, tenant.ErrInvalidName) {
			t.Errorf("NormalizeName(%q) err = %v, want ErrInvalidName", bad, err)
		}
	}
}
