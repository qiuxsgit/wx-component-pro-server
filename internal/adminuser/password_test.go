package adminuser_test

import (
	"errors"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
)

func TestHashAndVerifyRoundTrip(t *testing.T) {
	const plain = "correct-horse-battery"

	hash, err := adminuser.HashPassword(plain)
	if err != nil {
		t.Fatalf("HashPassword() error = %v", err)
	}
	if strings.Contains(hash, plain) {
		t.Fatal("哈希里出现了明文片段")
	}
	if err := adminuser.VerifyPassword(hash, plain); err != nil {
		t.Fatalf("VerifyPassword() error = %v", err)
	}
}

func TestVerifyRejectsWrongPassword(t *testing.T) {
	hash, _ := adminuser.HashPassword("correct-horse-battery")

	err := adminuser.VerifyPassword(hash, "wrong-horse-battery")
	if !errors.Is(err, adminuser.ErrBadCredentials) {
		t.Fatalf("err = %v, want ErrBadCredentials", err)
	}
}

// 哈希本身损坏也必须归 ErrBadCredentials：调用方只有一条失败路径，
// 不会因为错误类型不同而在响应里泄露「这个用户存在但库坏了」。
func TestVerifyRejectsMalformedHash(t *testing.T) {
	err := adminuser.VerifyPassword("not-a-bcrypt-hash", "whatever")
	if !errors.Is(err, adminuser.ErrBadCredentials) {
		t.Fatalf("err = %v, want ErrBadCredentials", err)
	}
}

func TestHashRejectsShortPassword(t *testing.T) {
	_, err := adminuser.HashPassword(strings.Repeat("a", adminuser.MinPasswordLen-1))
	if !errors.Is(err, adminuser.ErrPasswordTooShort) {
		t.Fatalf("err = %v, want ErrPasswordTooShort", err)
	}
}

// 超过 72 字节必须有自己的哨兵。
//
// bcrypt.GenerateFromPassword 对 >72 字节的输入本来就会失败，但那个错误经
// HashPassword 的 fmt.Errorf 包装后落进 handler 的 default 分支，会变成
// 500「初始化失败，请检查服务商凭据是否正确」—— 把人指到完全无关的地方。
func TestHashRejectsLongPassword(t *testing.T) {
	_, err := adminuser.HashPassword(strings.Repeat("a", adminuser.MaxPasswordLen+1))
	if !errors.Is(err, adminuser.ErrPasswordTooLong) {
		t.Fatalf("err = %v, want ErrPasswordTooLong", err)
	}
	// 恰好 72 字节必须放行：边界属于合法区间。
	if _, err := adminuser.HashPassword(strings.Repeat("a", adminuser.MaxPasswordLen)); err != nil {
		t.Fatalf("%d 字节被拒了: %v", adminuser.MaxPasswordLen, err)
	}
}

// 长度数的是字节不是字符：中文口令最容易踩这条。
//
// 2 个汉字 = 6 字节，刚好够下限；25 个汉字 = 75 字节，超上限。
// 把校验改成按 rune 计数会同时放进 2 字符的弱口令和 bcrypt 咽不下的长输入。
func TestPasswordLenCountsBytesNotRunes(t *testing.T) {
	const han = "密" // UTF-8 3 字节

	short := strings.Repeat(han, 1) // 3 字节
	if _, err := adminuser.HashPassword(short); !errors.Is(err, adminuser.ErrPasswordTooShort) {
		t.Errorf("1 个汉字（3 字节）err = %v, want ErrPasswordTooShort", err)
	}
	ok := strings.Repeat(han, 2) // 6 字节，正好达标
	if _, err := adminuser.HashPassword(ok); err != nil {
		t.Errorf("2 个汉字（6 字节）被拒了: %v", err)
	}
	long := strings.Repeat(han, 25) // 75 字节
	if _, err := adminuser.HashPassword(long); !errors.Is(err, adminuser.ErrPasswordTooLong) {
		t.Errorf("25 个汉字（75 字节）err = %v, want ErrPasswordTooLong", err)
	}
}

// 两次哈希同一明文必须不同（bcrypt 自带随机 salt）。
func TestHashUsesSalt(t *testing.T) {
	h1, _ := adminuser.HashPassword("correct-horse-battery")
	h2, _ := adminuser.HashPassword("correct-horse-battery")
	if h1 == h2 {
		t.Fatal("两次哈希结果相同，salt 未生效")
	}
}
