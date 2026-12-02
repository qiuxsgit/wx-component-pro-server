package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseDotEnvLine(t *testing.T) {
	cases := []struct {
		name    string
		line    string
		wantKey string
		wantVal string
		wantOK  bool
		wantErr bool
	}{
		{name: "空行", line: "   ", wantOK: false},
		{name: "注释", line: "# DB_PASSWORD=x", wantOK: false},
		{name: "普通键值", line: "DB_NAME=wx_component_pro", wantKey: "DB_NAME", wantVal: "wx_component_pro", wantOK: true},
		{name: "等号两侧有空格", line: "DB_NAME = wx_component_pro ", wantKey: "DB_NAME", wantVal: "wx_component_pro", wantOK: true},
		{name: "export 前缀", line: "export DB_USER=appuser", wantKey: "DB_USER", wantVal: "appuser", wantOK: true},
		{name: "值里有等号", line: "K=a=b", wantKey: "K", wantVal: "a=b", wantOK: true},
		// 真实的 .env 里就有 DB_PASSWORD=Pa55@word 这种带符号的值。
		{name: "值里有特殊符号", line: "DB_PASSWORD=Pa55@word", wantKey: "DB_PASSWORD", wantVal: "Pa55@word", wantOK: true},
		{name: "单引号原样", line: `K='a b\n#c'`, wantKey: "K", wantVal: `a b\n#c`, wantOK: true},
		{name: "双引号转义", line: `K="a\nb"`, wantKey: "K", wantVal: "a\nb", wantOK: true},
		// 与 bash `source` 对齐：空格后的 # 是注释，紧贴的 # 不是。
		{name: "空格后井号是注释", line: "K=v # 说明", wantKey: "K", wantVal: "v", wantOK: true},
		{name: "紧贴的井号属于值", line: "K=v#1", wantKey: "K", wantVal: "v#1", wantOK: true},
		{name: "空值", line: "K=", wantKey: "K", wantVal: "", wantOK: true},
		{name: "没有等号", line: "JUST_A_WORD", wantErr: true},
		{name: "键名非法", line: "2FOO=1", wantErr: true},
		{name: "键名带空格", line: "A B=1", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			key, val, ok, err := parseDotEnvLine(tc.line)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseDotEnvLine(%q) 期望报错，实际 key=%q val=%q", tc.line, key, val)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseDotEnvLine(%q) error = %v", tc.line, err)
			}
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if !ok {
				return
			}
			if key != tc.wantKey || val != tc.wantVal {
				t.Errorf("= (%q, %q), want (%q, %q)", key, val, tc.wantKey, tc.wantVal)
			}
		})
	}
}

// writeEnvFile 写一个临时 .env 并让 ENV_FILE 指向它。
func writeEnvFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("写临时 .env: %v", err)
	}
	t.Setenv("ENV_FILE", path)
	return path
}

// unsetAfter 让 loadDotEnv 用 os.Setenv 设进去的键在用例结束后被清掉——
// 它绕过了 t.Setenv 的自动回滚，不清会污染同一进程里的后续用例。
func unsetAfter(t *testing.T, keys ...string) {
	t.Helper()
	for _, k := range keys {
		if _, exists := os.LookupEnv(k); exists {
			t.Fatalf("用例前置条件不成立：%s 已存在", k)
		}
	}
	t.Cleanup(func() {
		for _, k := range keys {
			_ = os.Unsetenv(k)
		}
	})
}

func TestLoadDotEnvFillsMissingKeys(t *testing.T) {
	unsetAfter(t, "WXC_TEST_ALPHA", "WXC_TEST_BETA")
	writeEnvFile(t, "WXC_TEST_ALPHA=1\n\n# 注释\nWXC_TEST_BETA=two words\n")

	if err := loadDotEnv(); err != nil {
		t.Fatalf("loadDotEnv() error = %v", err)
	}
	if got := os.Getenv("WXC_TEST_ALPHA"); got != "1" {
		t.Errorf("WXC_TEST_ALPHA = %q, want %q", got, "1")
	}
	if got := os.Getenv("WXC_TEST_BETA"); got != "two words" {
		t.Errorf("WXC_TEST_BETA = %q, want %q", got, "two words")
	}
}

// 已有环境变量优先：server.sh 那条路径上环境已经齐了，文件不能反过来盖掉它，
// 否则「临时改个变量跑一次」这种排查手段会失效。
func TestLoadDotEnvDoesNotOverrideExistingEnv(t *testing.T) {
	t.Setenv("WXC_TEST_GAMMA", "from-shell")
	writeEnvFile(t, "WXC_TEST_GAMMA=from-file\n")

	if err := loadDotEnv(); err != nil {
		t.Fatalf("loadDotEnv() error = %v", err)
	}
	if got := os.Getenv("WXC_TEST_GAMMA"); got != "from-shell" {
		t.Errorf("WXC_TEST_GAMMA = %q, want %q", got, "from-shell")
	}
}

func TestLoadDotEnvMissingFileIsNotAnError(t *testing.T) {
	t.Setenv("ENV_FILE", filepath.Join(t.TempDir(), "nope.env"))

	if err := loadDotEnv(); err != nil {
		t.Fatalf("loadDotEnv() error = %v, want nil（环境变量可以完全来自 shell）", err)
	}
}

// 坏行必须报错，且**错误信息里不能出现该行内容**——.env 里就是密码与主密钥。
func TestLoadDotEnvBadLineErrsWithoutLeakingSecrets(t *testing.T) {
	writeEnvFile(t, "GOOD=1\nthis is not a pair\nDB_PASSWORD=s3cr3t\n")

	err := loadDotEnv()
	if err == nil {
		t.Fatal("loadDotEnv() = nil, want error")
	}
	if !strings.Contains(err.Error(), "第 2 行") {
		t.Errorf("错误信息应指出行号，实际 = %v", err)
	}
	if strings.Contains(err.Error(), "this is not a pair") {
		t.Errorf("错误信息不得回显行内容，实际 = %v", err)
	}
}

// 这条钉住的就是那个现场：直接跑 admin-cli，.env 在旁边躺着，
// 以前报「CONFIG_ENCRYPTION_KEY 必填但为空」，现在必须能起来。
func TestLoadReadsRequiredKeyFromDotEnv(t *testing.T) {
	unsetAfter(t, "CONFIG_ENCRYPTION_KEY", "WXC_TEST_DB_NAME")
	writeEnvFile(t, "CONFIG_ENCRYPTION_KEY="+strings.Repeat("ab", 32)+"\nDB_NAME=wx_component_pro\n")
	// DB_NAME 已经是缺省值，另用一个键确认文件真的被读了。
	t.Cleanup(func() { _ = os.Unsetenv("DB_NAME") })

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Security.EncryptionKey != strings.Repeat("ab", 32) {
		t.Errorf("EncryptionKey 未从 .env 读到，实际 = %q", cfg.Security.EncryptionKey)
	}
}

// 部署布局是 $APP_DIR/bin/<binary> + $APP_DIR/.env：在哪个目录敲命令都该找得到。
func TestFindDotEnvResolvesRelativeToExecutable(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Skipf("拿不到可执行文件路径: %v", err)
	}
	path := filepath.Join(filepath.Dir(exe), "..", ".env")
	if err := os.WriteFile(path, []byte("WXC_TEST_DELTA=1\n"), 0o600); err != nil {
		t.Skipf("测试二进制上级目录不可写: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(path) })

	got, ok := findDotEnv()
	if !ok || got != path {
		t.Fatalf("findDotEnv() = (%q, %v), want (%q, true)", got, ok, path)
	}
}
