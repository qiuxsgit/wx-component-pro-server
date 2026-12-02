// Package version 暴露二进制的构建信息：语义版本、CI 构建号、构建时间，以及进程启动时间。
//
// Version / BuildNum / BuildTime 由部署脚本在编译期用 -ldflags 注入（见 scripts/deploy-lib.sh
// 的 stamp_version）。未注入时取占位默认值，本地 `go run ./cmd/server` 会看到 "dev"。
//
// [重要] 本包**不得** import 任何 internal/ 包。它被 cmd/ 与将来的版本端点引用，
// 保持零依赖才不会在装配顺序里制造环。
package version

import "time"

var (
	// Version 语义版本号，由 ldflags 注入。生产发版时锁定为 git tag，如 "v0.0.10-20260816"。
	Version = "dev"
	// BuildNum CI 构建号，由 ldflags 注入，取 Jenkins 的 ${BUILD_NUMBER}。
	BuildNum = "0"
	// BuildTime 构建时间（RFC3339，UTC），由 ldflags 注入。
	BuildTime = "unknown"
)

var (
	startTime = time.Now()
	// cnLoc 用固定偏移而不是 time.LoadLocation("Asia/Shanghai")：后者依赖运行环境有
	// tzdata，而部署产物是 CGO_ENABLED=0 的静态二进制、跑在可能没装 tzdata 的机器上。
	// 中国不实行夏令时，UTC+8 全年恒定，固定偏移不会错。
	cnLoc = time.FixedZone("CST", 8*60*60)
)

// Info 是版本信息快照。字段名用小驼峰，与 /api 标准信封里其它响应保持一致。
type Info struct {
	Version   string `json:"version"`
	BuildNum  string `json:"buildNum"`
	BuildTime string `json:"buildTime"`
	Uptime    string `json:"uptime"`
}

// Snapshot 返回当前版本信息（uptime 实时计算）。
func Snapshot() Info {
	return Info{
		Version:   Version,
		BuildNum:  BuildNum,
		BuildTime: DisplayBuildTime(),
		Uptime:    time.Since(startTime).Truncate(time.Second).String(),
	}
}

// DisplayBuildTime 把注入的 RFC3339 UTC 时间转成北京时间的 "2006-01-02 15:04:05"，便于人眼读。
// 未注入或解析失败时原样返回，不吞掉信息。
func DisplayBuildTime() string {
	if BuildTime == "" || BuildTime == "unknown" {
		return BuildTime
	}
	t, err := time.Parse(time.RFC3339, BuildTime)
	if err != nil {
		return BuildTime
	}
	return t.In(cnLoc).Format("2006-01-02 15:04:05")
}
