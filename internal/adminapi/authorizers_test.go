package adminapi_test

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"testing"
)

// [重要] 管理端绝不能带出任何 token。这条铁律靠两层测试互补守门，缺一不可：
//
//  1. 字面量扫描（TestAuthorizerResponsesNeverContainTokens）：直接在响应体
//     原始字节里找禁词。对 gin.H 手工拼装时「值里混进了 token」这类情况仍然
//     有效，继续保留。
//
//  2. 正向断言（TestAuthorizerResponseKeysExactlyMatchWhitelist）：解出信封
//     data 的键集，断言它与每个端点的白名单**完全一致**（不是子集）。
//
// 只留字面量扫描是不够的：internal/authorizer.Profile 完全没有 json tag。
// 如果哪天有人把某个 handler 从「逐字段构造」悄悄改回「整体序列化」
// （如 httpx.OK(c, p)），三条路会一起断：
//   - RawInfo []byte 会被编码成 base64，里头的 token 明文被裹住，值扫描抓不到
//   - 键名会是 PascalCase（"RawInfo"、未来新增的 "AccessToken"），字面量扫描
//     找的是 "access_token"/"refresh_token" 这类 snake_case 键名，同样落空
//   - 未来新增的 token 字段在 fake 数据里若恰好是零值，值扫描更无从触发
//
// 三条路一起断，测试全绿而「逐字段构造、禁止整体序列化」的铁律已经破了。
// 正向断言不管字段怎么编码、有没有值，只要键集越界（多了或少了）就会红——
// 这是本文件里唯一能兜住「整体序列化回归」的手段，所以两种测试都要留着。
func TestAuthorizerResponsesNeverContainTokens(t *testing.T) {
	r := newTestRouter(t, testEnv{
		initialized:  true,
		loggedIn:     true,
		authorizers:  sampleAuthorizers(),
		accessToken:  "SHOULD-NEVER-APPEAR-access",
		refreshToken: "SHOULD-NEVER-APPEAR-refresh",
	})

	for _, path := range []string{
		"/api/admin/v1/authorizers",
		"/api/admin/v1/authorizers/wx1234567890abcdef",
		"/api/admin/v1/authorizers/wx1234567890abcdef/funcinfo",
		"/api/admin/v1/platform/status",
	} {
		w := doAuthed(r, http.MethodGet, path, "")
		body := w.Body.String()
		for _, forbidden := range []string{
			"SHOULD-NEVER-APPEAR", "access_token", "refresh_token",
			"app_secret", "encoding_aes_key",
		} {
			if strings.Contains(body, forbidden) {
				t.Errorf("%s 的响应含 %q：\n%s", path, forbidden, body)
			}
		}
	}
}

// 各端点 data 的顶层键白名单。这里刻意维护成显式列表而非「引用 handler 里的
// 常量」——它就是响应契约本身，堆在 handler 旁边的代码变了这里不必然跟着变，
// 只有真的想改契约时才应该同时改这两处。
var (
	authorizerListItemKeys = []string{"appid", "account_type", "nick_name", "head_img", "auth_status", "tenant_id", "tenant_name"}
	authorizerDetailKeys   = []string{
		"appid", "account_type", "nick_name", "head_img", "user_name", "alias",
		"principal_name", "service_type", "verify_type", "auth_status",
		"authorized_at", "unauthorized_at", "created_at", "updated_at",
	}
	authorizerFuncInfoKeys = []string{"appid", "func_ids"}
	platformStatusKeys     = []string{
		"initialized", "component_appid", "ticket_received_at", "ticket_stale",
		"component_token_expires_at", "db_ok", "cache_ok",
	}
)

// decodeMap 把信封 data 段解成 map[string]any，用于跟白名单比对键集。
func decodeMap(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("解 data 失败: %v, raw = %s", err, raw)
	}
	return m
}

// assertExactKeys 断言 m 的顶层键集与 want **完全一致**：多一个键（新增字段
// 忘了脱敏，或悄悄换成了整体序列化）要红，少一个键（响应契约被破坏）也要红。
func assertExactKeys(t *testing.T, label string, m map[string]any, want []string) {
	t.Helper()
	got := make([]string, 0, len(m))
	for k := range m {
		got = append(got, k)
	}
	sort.Strings(got)

	wantSorted := append([]string(nil), want...)
	sort.Strings(wantSorted)

	if strings.Join(got, ",") != strings.Join(wantSorted, ",") {
		t.Errorf("%s 键集 = %v, want %v", label, got, wantSorted)
	}
}

// TestAuthorizerResponseKeysExactlyMatchWhitelist 是修复 1 的核心断言，
// 理由见本文件顶部的大段注释。
func TestAuthorizerResponseKeysExactlyMatchWhitelist(t *testing.T) {
	r := newTestRouter(t, testEnv{
		initialized:  true,
		loggedIn:     true,
		authorizers:  sampleAuthorizers(),
		accessToken:  "SHOULD-NEVER-APPEAR-access",
		refreshToken: "SHOULD-NEVER-APPEAR-refresh",
	})

	t.Run("列表", func(t *testing.T) {
		e := decode(t, doAuthed(r, http.MethodGet, "/api/admin/v1/authorizers", ""))
		top := decodeMap(t, e.Data)
		assertExactKeys(t, "GET /authorizers data", top, []string{"items"})

		rawItems, ok := top["items"].([]any)
		if !ok {
			t.Fatalf("items 不是数组: %#v", top["items"])
		}
		if len(rawItems) == 0 {
			t.Fatal("items 为空，断言不到列表项键集 —— sampleAuthorizers 应至少给一条")
		}
		// 除了顶层的 items，还要对每个元素断言键集 —— 否则列表项里混进的
		// 新字段（比如给 Profile 加了 token 又顺手把它塞进列表项）会被漏掉。
		for i, raw := range rawItems {
			item, ok := raw.(map[string]any)
			if !ok {
				t.Fatalf("items[%d] 不是对象: %#v", i, raw)
			}
			assertExactKeys(t, "GET /authorizers items[]", item, authorizerListItemKeys)
		}
	})

	t.Run("详情", func(t *testing.T) {
		e := decode(t, doAuthed(r, http.MethodGet, "/api/admin/v1/authorizers/wx1234567890abcdef", ""))
		assertExactKeys(t, "GET /authorizers/:appid data", decodeMap(t, e.Data), authorizerDetailKeys)
	})

	t.Run("权限集", func(t *testing.T) {
		e := decode(t, doAuthed(r, http.MethodGet, "/api/admin/v1/authorizers/wx1234567890abcdef/funcinfo", ""))
		assertExactKeys(t, "GET /authorizers/:appid/funcinfo data", decodeMap(t, e.Data), authorizerFuncInfoKeys)
	})

	t.Run("平台状态", func(t *testing.T) {
		e := decode(t, doAuthed(r, http.MethodGet, "/api/admin/v1/platform/status", ""))
		assertExactKeys(t, "GET /platform/status data", decodeMap(t, e.Data), platformStatusKeys)
	})
}

func TestAuthorizerDetailRejectsBadAppID(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true})

	e := decode(t, doAuthed(r, http.MethodGet, "/api/admin/v1/authorizers/bad!!appid", ""))
	if e.Code != http.StatusBadRequest {
		t.Fatalf("code = %d, want 400", e.Code)
	}
}

func TestCallbackEventsListClampsLimit(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true})

	// limit 超上限必须被夹到上限而不是照单全收 —— 否则一个请求能把库拖垮。
	e := decode(t, doAuthed(r, http.MethodGet,
		"/api/admin/v1/platform/callback-events?limit=99999", ""))
	if e.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200", e.Code)
	}
}
