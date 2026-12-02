package cache

import (
	"context"
	"fmt"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/config"
)

// pingTimeout 是启动期探测缓存后端可达性的超时。
const pingTimeout = 5 * time.Second

// New 按配置选择缓存后端。多实例部署必须选 redis：
// local 后端的锁与取号不跨进程，会导致重复取号与并发刷新。
//
// 构造后会做一次带超时的 Ping：database.Open 对 MySQL 有 5s 探测，配错地址起不来；
// 而 go-redis 的 client 是惰性连接的，构造不出错不代表能连上——两者必须对齐，
// 否则 REDIS_ADDR 配错一个字符时进程仍会「健康」启动，只在每次业务调用时静默失败。
func New(ctx context.Context, c config.CacheConfig) (Cache, error) {
	var mc Cache
	switch c.Type {
	case "local", "":
		mc = NewLocal()
	case "redis":
		mc = NewRedis(c.RedisAddr, c.RedisPassword, c.RedisDB)
	default:
		return nil, fmt.Errorf("cache.New: 未知 MC_TYPE %q（可选 local / redis）", c.Type)
	}

	pingCtx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	if err := mc.Ping(pingCtx); err != nil {
		return nil, fmt.Errorf("cache.New: 探测缓存后端失败: %w", err)
	}
	return mc, nil
}
