package httpx

import "testing"

// 子码的三条不变量：5 位、前三位是本项目用到的 HTTP 语义码、互不重复。
// 新增子码时把它加进 allSubCodes，这条测试就会替你检查。
func TestSubCodesAreConsistent(t *testing.T) {
	allowed := map[int]bool{400: true, 401: true, 403: true, 404: true, 409: true, 429: true, 502: true}
	seen := map[int]bool{}
	for _, sc := range allSubCodes {
		if sc < 10000 || sc > 99999 {
			t.Errorf("subCode %d 不是 5 位", sc)
		}
		if !allowed[sc/100] {
			t.Errorf("subCode %d 的前三位 %d 不是允许的 code", sc, sc/100)
		}
		if sc%100 == 0 {
			t.Errorf("subCode %d 以 00 结尾，那是 ErrorL 自动填的通用码，不能当具体码", sc)
		}
		if seen[sc] {
			t.Errorf("subCode %d 重复", sc)
		}
		seen[sc] = true
	}
}
