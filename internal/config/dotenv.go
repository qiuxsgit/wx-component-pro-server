package config

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// envFileName 是自动加载的配置文件名。
const envFileName = ".env"

// loadDotEnv 在读环境变量之前，把 .env 里的键值补进进程环境。
//
// [重要] 为什么二进制自己读而不是交给启动脚本 source：`server` 有 server.sh 替它
// `set -a; source .env`，`admin-cli` 却是运维直接在目标机上敲的，没有那一层。
// 结果就是 `./bin/admin-cli import-legacy ...` 一上来报
// 「config.Load: 环境变量 CONFIG_ENCRYPTION_KEY 必填但为空」，而 .env 就躺在上一级目录——
// 现场极易误判成主密钥配错。让 Load 自己找这个文件，两个二进制的行为才真正一致。
//
// **已存在的环境变量优先**，文件只补缺失项：server.sh 那条路径上环境已经齐了，
// 这里就是个空操作；容器/systemd 里注入的变量也不会被文件里的陈旧值盖掉。
//
// 找不到文件不是错误（环境变量可以完全来自 shell 或 systemd）；
// 文件存在但读不动或有坏行则**报错退出**——静默跳过会让「密码那行写错了」
// 表现成连不上库，比直接报错难查得多。
func loadDotEnv() error {
	path, ok := findDotEnv()
	if !ok {
		return nil
	}

	f, err := os.Open(path) // #nosec G304 -- 路径由 ENV_FILE 或部署目录推导，非用户输入
	if err != nil {
		return fmt.Errorf("config.Load: 打开 %s: %w", path, err)
	}
	defer func() { _ = f.Close() }() //nolint:errcheck // 只读句柄，关闭失败无后果

	sc := bufio.NewScanner(f)
	for line := 1; sc.Scan(); line++ {
		key, val, ok, err := parseDotEnvLine(sc.Text())
		if err != nil {
			// [重要] 只报文件名与行号，绝不回显该行内容——.env 里就是 DB 密码与主密钥。
			return fmt.Errorf("config.Load: 解析 %s 第 %d 行: %w", path, line, err)
		}
		if !ok {
			continue
		}
		if _, exists := os.LookupEnv(key); exists {
			continue
		}
		if err := os.Setenv(key, val); err != nil {
			return fmt.Errorf("config.Load: 设置环境变量 %s: %w", key, err)
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("config.Load: 读取 %s: %w", path, err)
	}
	return nil
}

// findDotEnv 按三处依次找 .env，第一个存在的即采用：
//
//  1. ENV_FILE 指定的路径（显式覆盖，与 server.sh 的同名旋钮一致）；
//  2. 可执行文件所在目录的**上一级**——部署布局是 $APP_DIR/bin/<binary> 与 $APP_DIR/.env，
//     这条让「在哪个目录敲命令」不再影响结果（LOG_FILE / SETUP_TOKEN_FILE 的相对路径坑就出在这）；
//  3. 当前工作目录——本地开发 `go run ./cmd/server` 走的是这条（那时可执行文件在临时构建目录里）。
func findDotEnv() (string, bool) {
	if p := os.Getenv("ENV_FILE"); p != "" {
		if isRegularFile(p) {
			return p, true
		}
		return "", false
	}
	if exe, err := os.Executable(); err == nil {
		if p := filepath.Join(filepath.Dir(exe), "..", envFileName); isRegularFile(p) {
			return p, true
		}
	}
	if isRegularFile(envFileName) {
		return envFileName, true
	}
	return "", false
}

func isRegularFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

// parseDotEnvLine 解析一行，返回键值。ok=false 表示该行是空行或注释。
//
// 取值规则**刻意与 bash `source` 对齐**——同一个文件 server.sh 也在 source，
// 两边理解不一致就会出现「脚本起的服务好好的、CLI 却连不上库」这种查不动的问题：
//   - 允许 `export KEY=VALUE` 前缀
//   - 单引号内原样取值，不做任何转义
//   - 双引号内处理 \n \t \" \\
//   - 无引号时，空格后的 # 起注释（`A=b #c` → `b`），而 `A=b#c` → `b#c`
func parseDotEnvLine(raw string) (key, val string, ok bool, err error) {
	// 文件首行可能带 BOM（Windows 编辑器存的），带着它键名就成了 "<BOM>PORT"。
	line := strings.TrimSpace(strings.TrimPrefix(raw, "\ufeff"))
	if line == "" || strings.HasPrefix(line, "#") {
		return "", "", false, nil
	}
	line = strings.TrimPrefix(line, "export ")

	name, value, found := strings.Cut(line, "=")
	if !found {
		return "", "", false, fmt.Errorf("不是 KEY=VALUE 形式")
	}
	name = strings.TrimSpace(name)
	if !validEnvKey(name) {
		return "", "", false, fmt.Errorf("键名 %q 不合法（须为字母或下划线开头的字母数字下划线组合）", name)
	}

	value = strings.TrimSpace(value)
	switch {
	case len(value) >= 2 && strings.HasPrefix(value, "'") && strings.HasSuffix(value, "'"):
		value = value[1 : len(value)-1]
	case len(value) >= 2 && strings.HasPrefix(value, `"`) && strings.HasSuffix(value, `"`):
		value = unescapeDoubleQuoted(value[1 : len(value)-1])
	default:
		if i := strings.Index(value, " #"); i >= 0 {
			value = strings.TrimSpace(value[:i])
		}
	}
	return name, value, true, nil
}

func validEnvKey(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		switch {
		case r == '_':
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9' && i > 0:
		default:
			return false
		}
	}
	return true
}

var doubleQuotedUnescaper = strings.NewReplacer(
	`\n`, "\n",
	`\t`, "\t",
	`\"`, `"`,
	`\\`, `\`,
)

func unescapeDoubleQuoted(s string) string { return doubleQuotedUnescaper.Replace(s) }
