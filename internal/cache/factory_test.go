package cache_test

import (
	"context"
	fmt "fmt"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/config"
)

// TestNewSelectsBackendByType 覆盖不需要真实网络连接的分支：local 后端 Ping 恒成功，
// 未知类型在选型阶段就报错，两者都不会走到 Ping。redis 后端的探测行为见
// TestNewProbesRedisBackendAndFailsWhenUnreachable。
func TestNewSelectsBackendByType(t *testing.T) {
	cases := []struct {
		name    string
		cfgType string
		want    string // 期望构造出的具体类型
		wantErr bool
	}{
		{name: "空串按默认走 local", cfgType: "", want: "*cache.Local"},
		{name: "显式 local", cfgType: "local", want: "*cache.Local"},
		{name: "未知类型必须报错", cfgType: "memcached", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := cache.New(context.Background(), config.CacheConfig{
				Type:      tc.cfgType,
				RedisAddr: "127.0.0.1:6379",
			})
			if tc.wantErr {
				if err == nil {
					t.Fatalf("New(%q) error = nil, want error", tc.cfgType)
				}
				return
			}
			if err != nil {
				t.Fatalf("New(%q) error = %v", tc.cfgType, err)
			}
			if name := fmt.Sprintf("%T", got); name != tc.want {
				t.Fatalf("New(%q) 构造出 %s, want %s", tc.cfgType, name, tc.want)
			}
		})
	}
}

// TestNewProbesRedisBackendAndFailsWhenUnreachable 覆盖 I-2a：cache.New 必须在启动期
// 探测 redis 后端是否可达，而不是像 go-redis 的惰性连接那样「构造不报错」。
// 127.0.0.1:1 是本机保留端口，测试环境必然无人监听，Ping 会立即被拒绝——
// 这正是「REDIS_ADDR 配错一个字符」这类故障在启动期就该暴露出来的场景。
func TestNewProbesRedisBackendAndFailsWhenUnreachable(t *testing.T) {
	_, err := cache.New(context.Background(), config.CacheConfig{
		Type:      "redis",
		RedisAddr: "127.0.0.1:1",
	})
	if err == nil {
		t.Fatal("New() error = nil, want 探测不可达地址应报错")
	}
}
