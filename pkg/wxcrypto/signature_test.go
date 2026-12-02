package wxcrypto_test

import (
	"crypto/sha1"
	"encoding/hex"
	"sort"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxcrypto"
)

// referenceSign 是微信文档描述的算法，用来交叉验证实现，避免两边同错。
func referenceSign(items ...string) string {
	sort.Strings(items)
	sum := sha1.Sum([]byte(strings.Join(items, "")))
	return hex.EncodeToString(sum[:])
}

func TestSignMatchesReferenceRegardlessOfArgOrder(t *testing.T) {
	const (
		token     = "mytoken"
		timestamp = "1409304348"
		nonce     = "xxxxxx"
		encrypt   = "abcdefg"
	)

	want := referenceSign(token, timestamp, nonce, encrypt)
	if got := wxcrypto.Sign(token, timestamp, nonce, encrypt); got != want {
		t.Fatalf("Sign() = %q, want %q", got, want)
	}

	// 排序生效则实参顺序不影响结果；只跑一种顺序的话，"顺序无关"这个性质其实没被断言。
	orders := [][4]string{
		{token, timestamp, nonce, encrypt},
		{timestamp, nonce, encrypt, token},
		{nonce, encrypt, token, timestamp},
		{encrypt, token, timestamp, nonce},
	}
	for i, o := range orders {
		if got := wxcrypto.Sign(o[0], o[1], o[2], o[3]); got != want {
			t.Fatalf("第 %d 种实参顺序 Sign() = %q, want %q", i, got, want)
		}
	}
}

func TestVerifySignature(t *testing.T) {
	const (
		token     = "mytoken"
		timestamp = "1409304348"
		nonce     = "xxxxxx"
		encrypt   = "abcdefg"
	)
	good := wxcrypto.Sign(token, timestamp, nonce, encrypt)

	cases := []struct {
		name string
		sig  string
		want bool
	}{
		{name: "正确签名", sig: good, want: true},
		{name: "错误签名", sig: "deadbeef", want: false},
		{name: "空签名", sig: "", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := wxcrypto.VerifySignature(token, timestamp, nonce, encrypt, tc.sig); got != tc.want {
				t.Fatalf("VerifySignature() = %v, want %v", got, tc.want)
			}
		})
	}
}
