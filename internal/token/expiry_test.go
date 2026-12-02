package token_test

import (
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/token"
)

// 正常路径：过期时刻应是"现在 + expires_in - pad"。
func TestExpiresAtFromAppliesSafetyPad(t *testing.T) {
	before := time.Now()
	got, err := token.ExpiresAtFrom(7200, 5*time.Minute)
	if err != nil {
		t.Fatalf("ExpiresAtFrom() error = %v", err)
	}
	after := time.Now()

	wantMin := before.Add(7200*time.Second - 5*time.Minute)
	wantMax := after.Add(7200*time.Second - 5*time.Minute)
	if got.Before(wantMin) || got.After(wantMax) {
		t.Fatalf("ExpiresAtFrom() = %v, want 落在 [%v, %v]", got, wantMin, wantMax)
	}
}

// ttl 不大于 pad 时不应倒扣：否则过期时刻会被推到调用时刻之前甚至更早，
// 让一个本来有效的短期 token 立刻被判定过期。
func TestExpiresAtFromSkipsPadWhenTTLNotLargerThanPad(t *testing.T) {
	before := time.Now()
	got, err := token.ExpiresAtFrom(60, 5*time.Minute) // 60s < 5min
	if err != nil {
		t.Fatalf("ExpiresAtFrom() error = %v", err)
	}
	if got.Before(before) {
		t.Fatalf("ExpiresAtFrom() = %v，不应早于调用时刻 %v", got, before)
	}
}

// expiresIn <= 0 必须报错，而不是静默把过期时刻设为"现在"：那会让缓存 TTL 变成
// 非正数、写缓存被跳过、每个请求都去取号——一次畸形响应就能变成持续的取号风暴，
// 把有配额的接口打进限流。
func TestExpiresAtFromRejectsNonPositiveExpiresIn(t *testing.T) {
	for _, expiresIn := range []int{0, -1, -100} {
		_, err := token.ExpiresAtFrom(expiresIn, 5*time.Minute)
		if err == nil {
			t.Fatalf("ExpiresAtFrom(%d, ...) error = nil, want 非 nil", expiresIn)
		}
		if !strings.Contains(err.Error(), "expires_in") {
			t.Fatalf("ExpiresAtFrom(%d, ...) error = %v, want 提及 expires_in", expiresIn, err)
		}
	}
}
