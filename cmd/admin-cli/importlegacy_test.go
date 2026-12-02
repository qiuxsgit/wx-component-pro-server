package main

import (
	"database/sql"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/config"
)

// 只传 schema 名，其余连接参数复用本服务的配置——用户明确要求的形态。
func TestLegacyDSNReusesCredentialsAndSwapsSchema(t *testing.T) {
	base := config.DBConfig{
		Host: "10.0.0.1", Port: 3307, User: "root", Password: "pw", Name: "wx_component_pro",
	}

	got := legacyDSN(base, "fast_wx_cms")
	want := "root:pw@tcp(10.0.0.1:3307)/fast_wx_cms?parseTime=true&charset=utf8mb4&loc=Local"
	if got != want {
		t.Fatalf("legacyDSN() = %q, want %q", got, want)
	}
	// 原配置不得被改动。
	if base.Name != "wx_component_pro" {
		t.Fatalf("base.Name 被修改为 %q", base.Name)
	}
}

func nullStr(s string) sql.NullString { return sql.NullString{String: s, Valid: true} }
func nullInt(n int64) sql.NullInt64   { return sql.NullInt64{Int64: n, Valid: true} }
func nullTime(t time.Time) sql.NullTime {
	return sql.NullTime{Time: t, Valid: true}
}

// 老库字段到本服务账号信息的映射。老库那几列都可空，且 is_mini_program /
// authorization_status 的语义是从 fast-wx-cms 的代码里推出来的（Constants.TRUE=1），
// 推错了不会报错、只会让管理端显示错的账号类型或状态——所以逐条钉住。
func TestLegacyProfileRowToProfile(t *testing.T) {
	authAt := time.Date(2024, 3, 1, 10, 0, 0, 0, time.Local)

	cases := []struct {
		name            string
		row             legacyProfileRow
		wantAccountType int8
		wantStatus      int8
		wantNick        string
	}{
		{
			name: "小程序已授权",
			row: legacyProfileRow{
				appID: "wxmini001", nickName: nullStr("测试小程序"), headImg: nullStr("http://x/y.png"),
				userName: nullStr("gh_abc"), alias: nullStr("alias1"), principalName: nullStr("某某公司"),
				serviceType: nullInt(2), verifyType: nullInt(0), isMiniProgram: nullInt(1),
				authStatus: nullInt(1), lastAuthAt: nullTime(authAt),
			},
			wantAccountType: 2, wantStatus: authorizer.AuthStatusAuthorized, wantNick: "测试小程序",
		},
		{
			name: "公众号已取消",
			row: legacyProfileRow{
				appID: "wxmp002", nickName: nullStr("测试公众号"), isMiniProgram: nullInt(0),
				authStatus: nullInt(0), unauthAt: nullTime(authAt),
			},
			wantAccountType: 1, wantStatus: authorizer.AuthStatusUnauthorized, wantNick: "测试公众号",
		},
		{
			// 猜成公众号会让小程序账号在管理端少掉三个页签，宁可留 0（未知）。
			name:            "is_mini_program 为 NULL 时账号类型留未知",
			row:             legacyProfileRow{appID: "wxunknown003"},
			wantAccountType: 0, wantStatus: authorizer.AuthStatusAuthorized,
		},
		{
			// 能出现在 wx_authorizer_info 里就是授权过的，误判成已取消会把正常账号标红。
			name:            "authorization_status 为 NULL 时按已授权",
			row:             legacyProfileRow{appID: "wxnull004", isMiniProgram: nullInt(1)},
			wantAccountType: 2, wantStatus: authorizer.AuthStatusAuthorized,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, status, at := tc.row.toProfile()

			if p.AppID != tc.row.appID {
				t.Errorf("AppID = %q, want %q", p.AppID, tc.row.appID)
			}
			if p.AccountType != tc.wantAccountType {
				t.Errorf("AccountType = %d, want %d", p.AccountType, tc.wantAccountType)
			}
			if status != tc.wantStatus {
				t.Errorf("status = %d, want %d", status, tc.wantStatus)
			}
			if p.NickName != tc.wantNick {
				t.Errorf("NickName = %q, want %q", p.NickName, tc.wantNick)
			}
			// 零值时刻会被 MySQL 的 DATETIME(6) 拒收，任何分支都不能返回它。
			if at.IsZero() {
				t.Error("statusTime 返回了零值时刻")
			}
			// 权限集与原文快照老库没有可靠来源，必须留空等后续补拉。
			if p.FuncIDs != nil || p.RawInfo != nil {
				t.Errorf("FuncIDs/RawInfo 应留空，实际 %v / %v", p.FuncIDs, p.RawInfo)
			}
		})
	}
}

// 状态时刻的取值优先级：取消看 un_authorization_time，授权看 last→first。
func TestLegacyProfileRowStatusTime(t *testing.T) {
	first := time.Date(2023, 1, 1, 0, 0, 0, 0, time.Local)
	last := time.Date(2024, 6, 1, 0, 0, 0, 0, time.Local)
	un := time.Date(2025, 2, 1, 0, 0, 0, 0, time.Local)

	row := legacyProfileRow{
		firstAuthAt: nullTime(first), lastAuthAt: nullTime(last), unauthAt: nullTime(un),
	}
	if got := row.statusTime(authorizer.AuthStatusAuthorized); !got.Equal(last) {
		t.Errorf("已授权取 %v, want last=%v", got, last)
	}
	if got := row.statusTime(authorizer.AuthStatusUnauthorized); !got.Equal(un) {
		t.Errorf("已取消取 %v, want un=%v", got, un)
	}

	// last 缺失时回落 first —— 老库早期数据只有首次授权时间。
	onlyFirst := legacyProfileRow{firstAuthAt: nullTime(first)}
	if got := onlyFirst.statusTime(authorizer.AuthStatusAuthorized); !got.Equal(first) {
		t.Errorf("仅有 first 时取 %v, want %v", got, first)
	}
}
