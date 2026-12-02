package secretbox_test

import (
	"errors"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/secretbox"
)

const testKey = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"

func TestSealOpenRoundTrip(t *testing.T) {
	b, err := secretbox.New(testKey)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	for _, plain := range []string{"", "s3cr3t", strings.Repeat("x", 512)} {
		sealed, err := b.Seal(plain)
		if err != nil {
			t.Fatalf("Seal(%q) error = %v", plain, err)
		}
		got, err := b.Open(sealed)
		if err != nil {
			t.Fatalf("Open() error = %v", err)
		}
		if got != plain {
			t.Errorf("round trip = %q, want %q", got, plain)
		}
	}
}

// 同一明文两次加密必须不同：nonce 每次重取，否则密文可比对推断明文是否变化。
func TestSealUsesFreshNonce(t *testing.T) {
	b, _ := secretbox.New(testKey)
	a1, _ := b.Seal("same")
	a2, _ := b.Seal("same")
	if a1 == a2 {
		t.Fatal("两次 Seal 结果相同，说明 nonce 被复用")
	}
}

func TestOpenWithWrongKeyFails(t *testing.T) {
	good, _ := secretbox.New(testKey)
	other, _ := secretbox.New(strings.Repeat("ab", 32))
	sealed, _ := good.Seal("s3cr3t")

	if _, err := other.Open(sealed); !errors.Is(err, secretbox.ErrDecrypt) {
		t.Fatalf("err = %v, want ErrDecrypt", err)
	}
}

func TestOpenRejectsTamperedAndMalformed(t *testing.T) {
	b, _ := secretbox.New(testKey)
	sealed, _ := b.Seal("s3cr3t")

	tests := map[string]string{
		"非 base64": "!!!not-base64!!!",
		"太短":       "AAAA",
		"篡改末位":     sealed[:len(sealed)-2] + "AA",
	}
	for name, input := range tests {
		if _, err := b.Open(input); !errors.Is(err, secretbox.ErrDecrypt) {
			t.Errorf("%s: err = %v, want ErrDecrypt", name, err)
		}
	}
}

func TestNewRejectsBadKey(t *testing.T) {
	tests := map[string]string{
		"空":     "",
		"非 hex": strings.Repeat("zz", 32),
		"长度不足":  strings.Repeat("ab", 16),
		"长度超出":  strings.Repeat("ab", 40),
	}
	for name, key := range tests {
		if _, err := secretbox.New(key); err == nil {
			t.Errorf("%s: New() error = nil, want non-nil", name)
		}
	}
}

// [重要] 主密钥格式错误时，错误信息里绝不能出现密钥内容。
// CONFIG_ENCRYPTION_KEY 是整套方案的根密钥，而这个错误几乎必然被上层
// 在启动失败时打进日志。有人日后把 %w 包裹加回来，这条会立刻变红。
func TestNewErrorNeverLeaksKeyMaterial(t *testing.T) {
	// 用一个在正常错误文案里绝不会出现的字符构造非法密钥。
	badKey := strings.Repeat("z", 64)

	_, err := secretbox.New(badKey)
	if err == nil {
		t.Fatal("New() error = nil, want non-nil")
	}
	if strings.ContainsAny(err.Error(), "z") {
		t.Errorf("错误信息泄露了主密钥字符: %q", err.Error())
	}
}
