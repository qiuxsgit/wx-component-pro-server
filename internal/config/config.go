// Package config 一次性读取全部环境变量，返回不可变的 Config。
// 禁止在其它包里散落 os.Getenv。
package config

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config 是进程的全部配置，构造期读一次，之后只读。
//
// [重要] 服务商四件套不在这里 —— 它们由 setup 向导写进 system_config 表并加密存储，
// 运行时由 internal/bootstrap 解密后装配。这里只保留解密它们所需的主密钥。
type Config struct {
	Port             string
	DB               DBConfig
	Log              LogConfig
	Cache            CacheConfig
	IDGen            IDGenConfig
	Security         SecurityConfig
	Dispatch         DispatchConfig
	Audit            AuditConfig
	Ops              OpsConfig
	OfficialAI       OfficialAIConfig
	MCPPublicOrigin  string
	ProjectMCPOrigin string
}

type OfficialAIConfig struct {
	Endpoint string
	Model    string
	Key      string
}

func (c OfficialAIConfig) Enabled() bool {
	u, err := url.Parse(c.Endpoint)
	return c.Model != "" && c.Key != "" && err == nil && u.Host != "" && u.User == nil && (u.Scheme == "https" || u.Scheme == "http")
}

// DBConfig 是 MySQL 连接参数。
type DBConfig struct {
	Host     string
	Port     int
	User     string
	Password string
	Name     string
}

// DSN 组装 go-sql-driver/mysql 的连接串。parseTime 必须为 true，
// 否则 DATETIME 无法扫进 time.Time。
func (c DBConfig) DSN() string {
	return fmt.Sprintf("%s:%s@tcp(%s:%d)/%s?parseTime=true&charset=utf8mb4&loc=Local",
		c.User, c.Password, c.Host, c.Port, c.Name)
}

// LogConfig 控制 slog 输出目的地与轮转策略。
type LogConfig struct {
	Level      string
	File       string
	MaxSizeMB  int
	MaxBackups int
	MaxAgeDays int
	Compress   bool
}

// CacheConfig 选择缓存后端。多实例部署必须为 redis。
type CacheConfig struct {
	Type          string
	RedisAddr     string
	RedisPassword string
	RedisDB       int
}

// IDGenConfig 是主键取号参数，id = Offset + (raw-1)*Step。
type IDGenConfig struct {
	Offset int64
	Step   int64
	Heal   bool
}

// ComponentConfig 是第三方平台自身的身份凭据。
//
// [重要] 它不再是环境变量的映射：值来自 system_config 表（三项密钥为 AES-GCM 密文，
// 由 bootstrap 解密后填充本结构体）。保留这个类型是因为 component.NewTokenService 等
// 既有构造器以它为参数——换成别的类型只会制造无谓的签名改动。
type ComponentConfig struct {
	AppID          string
	AppSecret      string
	Token          string
	EncodingAESKey string
}

// DispatchConfig 是授权方事件下推的参数。
type DispatchConfig struct {
	// Timeout 是单次下推的整体超时（含连接与读体）。
	//
	// 上限受微信的 5 秒约束：解密+幂等+落库约 50ms、加密+签名+拼回包约 5ms，
	// 默认 3.5s 之后还留 ~1.4s 给 TLS 握手与 DB 抖动。调大它要同步缩减其它环节预算。
	Timeout time.Duration
}

// AuditConfig 是令牌申请审计的异步写入参数。
//
// 三个数字合起来决定了「崩溃时最多丢多少条」与「多占多少内存」这两件事的取舍：
// 队列越大越不丢，但进程被 kill -9 时未落库的也越多。
type AuditConfig struct {
	// Enabled 为 false 时装 tokenaudit.Nop，四个采集点的代码在开关两侧完全一致。
	Enabled bool
	// QueueSize 是内存队列容量。满了就丢，绝不阻塞令牌接口。
	QueueSize int
	// BatchSize 是攒够多少条立刻落一批。
	BatchSize int
	// FlushInterval 是攒不够批时的兜底落库间隔。
	FlushInterval time.Duration
}

// OpsConfig 是 /ops 运维接口的配置。
type OpsConfig struct {
	// Token 是 X-Ops-Token 的期望值。
	//
	// [重要] 为空即**整组不注册**，不是「不鉴权」。没配密钥就让路由压根不存在，
	// 比放行安全，也比回 500 诚实。
	Token string
}

// SecurityConfig 是管理端与凭据加密相关的配置。
type SecurityConfig struct {
	// EncryptionKey 是 system_config 里三项密钥的 AES-256-GCM 主密钥，hex 编码 64 字符。
	// 丢失则库中密文永久不可解。删除服务商初始化记录后重走 setup，并重新录入加密的运营凭据。
	EncryptionKey string
	// SetupTokenFile 是初始 token 的落盘路径，权限 0600，初始化完成后删除。
	SetupTokenFile string
}

// Load 读取环境变量并校验必填项。
//
// 读之前先把 .env 补进环境（见 loadDotEnv）：两个二进制都调本函数，
// 所以 server 与 admin-cli 的配置来源完全一致，不依赖谁替它 source。
func Load() (*Config, error) {
	if err := loadDotEnv(); err != nil {
		return nil, err
	}

	db, err := databaseFromEnv()
	if err != nil {
		return nil, err
	}
	redisDB, err := envInt("REDIS_DB", 0)
	if err != nil {
		return nil, err
	}
	logMaxSize, err := envInt("LOG_MAX_SIZE_MB", 100)
	if err != nil {
		return nil, err
	}
	logMaxBackups, err := envInt("LOG_MAX_BACKUPS", 14)
	if err != nil {
		return nil, err
	}
	logMaxAge, err := envInt("LOG_MAX_AGE_DAYS", 30)
	if err != nil {
		return nil, err
	}
	logCompress, err := envBool("LOG_COMPRESS", true)
	if err != nil {
		return nil, err
	}
	idgenOffset, err := envInt("IDGEN_OFFSET", 1)
	if err != nil {
		return nil, err
	}
	idgenStep, err := envInt("IDGEN_STEP", 1)
	if err != nil {
		return nil, err
	}
	idgenHeal, err := envBool("IDGEN_HEAL", false)
	if err != nil {
		return nil, err
	}
	dispatchTimeoutMS, err := envInt("DISPATCH_TIMEOUT_MS", 3500)
	if err != nil {
		return nil, err
	}
	auditEnabled, err := envBool("TOKEN_AUDIT_ENABLED", true)
	if err != nil {
		return nil, err
	}
	auditQueueSize, err := envInt("TOKEN_AUDIT_QUEUE_SIZE", 4096)
	if err != nil {
		return nil, err
	}
	auditBatchSize, err := envInt("TOKEN_AUDIT_BATCH_SIZE", 200)
	if err != nil {
		return nil, err
	}
	auditFlushMS, err := envInt("TOKEN_AUDIT_FLUSH_MS", 1000)
	if err != nil {
		return nil, err
	}

	cfg := &Config{
		Port: env("PORT", "8080"),
		DB:   db,
		Log: LogConfig{
			Level:      env("LOG_LEVEL", "info"),
			File:       env("LOG_FILE", ""),
			MaxSizeMB:  logMaxSize,
			MaxBackups: logMaxBackups,
			MaxAgeDays: logMaxAge,
			Compress:   logCompress,
		},
		Cache: CacheConfig{
			Type:          env("MC_TYPE", "local"),
			RedisAddr:     env("REDIS_ADDR", "127.0.0.1:6379"),
			RedisPassword: env("REDIS_PASSWORD", ""),
			RedisDB:       redisDB,
		},
		IDGen: IDGenConfig{
			Offset: int64(idgenOffset),
			Step:   int64(idgenStep),
			Heal:   idgenHeal,
		},
		Security: SecurityConfig{
			EncryptionKey:  env("CONFIG_ENCRYPTION_KEY", ""),
			SetupTokenFile: env("SETUP_TOKEN_FILE", "./data/initial-setup-token"),
		},
		Dispatch: DispatchConfig{
			Timeout: time.Duration(dispatchTimeoutMS) * time.Millisecond,
		},
		Audit: AuditConfig{
			Enabled:       auditEnabled,
			QueueSize:     auditQueueSize,
			BatchSize:     auditBatchSize,
			FlushInterval: time.Duration(auditFlushMS) * time.Millisecond,
		},
		Ops: OpsConfig{
			Token: env("OPS_TOKEN", ""),
		},
		ProjectMCPOrigin: strings.TrimSpace(env("PROJECT_MCP_ORIGIN", "")),
		MCPPublicOrigin:  strings.TrimSpace(env("MCP_PUBLIC_ORIGIN", "")),
		OfficialAI: OfficialAIConfig{
			Endpoint: strings.TrimSpace(env("OFFICIAL_AI_ENDPOINT", "")),
			Model:    strings.TrimSpace(env("OFFICIAL_AI_MODEL", "")),
			Key:      strings.TrimSpace(env("OFFICIAL_AI_API_KEY", "")),
		},
	}

	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// LoadDatabase loads only the settings needed by an offline SQL command.
func LoadDatabase() (DBConfig, error) {
	if path := os.Getenv("ENV_FILE"); path != "" && !isRegularFile(path) {
		return DBConfig{}, errors.New("ENV_FILE 指定的配置文件不可用")
	}
	if err := loadDotEnv(); err != nil {
		return DBConfig{}, err
	}
	return databaseFromEnv()
}

func databaseFromEnv() (DBConfig, error) {
	port, err := envInt("DB_PORT", 3306)
	if err != nil {
		return DBConfig{}, err
	}
	return DBConfig{
		Host:     env("DB_HOST", "127.0.0.1"),
		Port:     port,
		User:     env("DB_USER", "root"),
		Password: env("DB_PASSWORD", ""),
		Name:     env("DB_NAME", "wxcp"),
	}, nil
}

// validate 只校验「缺了就跑不起来」的项，可选项交给使用方判断。
func (c *Config) validate() error {
	for key, origin := range map[string]string{"MCP_PUBLIC_ORIGIN": c.MCPPublicOrigin, "PROJECT_MCP_ORIGIN": c.ProjectMCPOrigin} {
		if origin == "" {
			continue
		}
		u, err := url.Parse(origin)
		if err != nil || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") {
			return errors.New("config.Load: " + key + " 须为完整 HTTP(S) 来源，不含路径、凭据或查询参数")
		}
	}
	if c.DB.Name == "" {
		return fmt.Errorf("config.Load: 环境变量 DB_NAME 必填但为空")
	}
	if c.Security.EncryptionKey == "" {
		return fmt.Errorf("config.Load: 环境变量 CONFIG_ENCRYPTION_KEY 必填但为空")
	}
	// 主密钥格式在启动期就校验：等到第一次解密才发现，故障点会离病根很远。
	//
	// [重要] 刻意不 %w 包裹底层错误：hex.InvalidByteError 的文本里带着那个非法字节
	// 本身（如 `invalid byte: U+007A 'z'`），而这里校验的正是 CONFIG_ENCRYPTION_KEY——
	// 整套加密方案的根密钥。参见 pkg/secretbox.New 同样的处理。
	if _, err := hex.DecodeString(c.Security.EncryptionKey); err != nil {
		return errors.New("config.Load: CONFIG_ENCRYPTION_KEY 须为 hex 编码")
	}
	if len(c.Security.EncryptionKey) != 64 {
		return fmt.Errorf("config.Load: CONFIG_ENCRYPTION_KEY 须为 64 个 hex 字符（32 字节），实际 %d",
			len(c.Security.EncryptionKey))
	}
	// 微信只给 5 秒，超时配到那之后等于每条回调都白等一场：微信早断连了。
	// 上界卡在 5s 而不是更宽松的值，就是不让人无意中配出这种状态。
	if c.Dispatch.Timeout <= 0 || c.Dispatch.Timeout > 5*time.Second {
		return fmt.Errorf("config.Load: DISPATCH_TIMEOUT_MS 须在 1..5000 之间，实际 %d",
			c.Dispatch.Timeout.Milliseconds())
	}
	// 审计三项在启动期校验，而不是靠 tokenaudit.NewAsync 的兜底默默改掉：
	// 把 QUEUE_SIZE 打错成 40（少了两个零）时，兜底会让它安静地跑着并大量丢记录，
	// 启动失败则是立刻可见的。
	if c.Audit.QueueSize < 256 || c.Audit.QueueSize > 65536 {
		return fmt.Errorf("config.Load: TOKEN_AUDIT_QUEUE_SIZE 须在 256..65536 之间，实际 %d",
			c.Audit.QueueSize)
	}
	if c.Audit.BatchSize < 1 || c.Audit.BatchSize > 1000 {
		return fmt.Errorf("config.Load: TOKEN_AUDIT_BATCH_SIZE 须在 1..1000 之间，实际 %d",
			c.Audit.BatchSize)
	}
	if c.Audit.BatchSize > c.Audit.QueueSize {
		return fmt.Errorf("config.Load: TOKEN_AUDIT_BATCH_SIZE(%d) 不得大于 TOKEN_AUDIT_QUEUE_SIZE(%d)，否则永远攒不满一批",
			c.Audit.BatchSize, c.Audit.QueueSize)
	}
	if c.Audit.FlushInterval < 100*time.Millisecond || c.Audit.FlushInterval > 10*time.Second {
		return fmt.Errorf("config.Load: TOKEN_AUDIT_FLUSH_MS 须在 100..10000 之间，实际 %d",
			c.Audit.FlushInterval.Milliseconds())
	}
	return nil
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) (int, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("config.Load: 环境变量 %s 需为整数, got %q: %w", key, v, err)
	}
	return n, nil
}

func envBool(key string, def bool) (bool, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("config.Load: 环境变量 %s 需为布尔值, got %q: %w", key, v, err)
	}
	return b, nil
}
