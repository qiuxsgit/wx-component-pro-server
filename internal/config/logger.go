package config

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	lumberjack "gopkg.in/natefinch/lumberjack.v2"
)

// NewLogger 按配置构造 slog.Logger。
// LOG_FILE 为空写 stdout；非空写该文件并启用应用内轮转。
// 文件不可写时向 stderr 打醒目告警并回退 stdout，绝不静默无日志。
func NewLogger(c LogConfig) (*slog.Logger, error) {
	var level slog.Level
	switch strings.ToLower(c.Level) {
	case "debug":
		level = slog.LevelDebug
	case "info", "":
		level = slog.LevelInfo
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	default:
		return nil, fmt.Errorf("config.NewLogger: 未知 LOG_LEVEL %q", c.Level)
	}

	var w io.Writer = os.Stdout
	if c.File != "" {
		if f, err := os.OpenFile(c.File, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "!!! LOG_FILE %q 不可写(%v)，已回退 stdout\n", c.File, err)
		} else {
			_ = f.Close() //nolint:errcheck // 仅为探测可写性打开，关闭失败不影响后续 lumberjack 接管
			w = &lumberjack.Logger{
				Filename:   c.File,
				MaxSize:    c.MaxSizeMB,
				MaxBackups: c.MaxBackups,
				MaxAge:     c.MaxAgeDays,
				Compress:   c.Compress,
			}
		}
	}

	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level})), nil
}
