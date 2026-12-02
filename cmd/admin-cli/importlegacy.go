package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/config"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/idgen"
)

// legacyDSN 复用本服务的连接参数，只把库名换成老库 schema。
// 用户要求只传 schema：host/port/user/password 两边相同。
func legacyDSN(base config.DBConfig, schema string) string {
	base.Name = schema // 值拷贝，不影响调用方
	return base.DSN()
}

// importCounts 是一趟导入的计数。四类分开报告，运维才判断得出该不该管：
// skipped 是老库那行本身没数据，existing 是本地已有而按默认语义跳过——含义完全不同。
type importCounts struct {
	scanned  int
	imported int
	skipped  int
	existing int
}

// importLegacy 从老库导入存量授权方：**凭据**（refresh_token）与**账号信息**两趟。
//
// 为什么必须导凭据：微信不提供查询 refresh_token 的接口，只有授权推送与 api_query_auth 会下发；
// api_get_authorizer_list 只返回 appid 列表。不导就得让所有存量商户重新授权。
//
// 为什么账号信息也要导：`authorizer` 表只有 authflow.CompleteAuthorization 会写，而它要
// auth_code——只有新授权或 authorized/updateauthorized 回调才有。存量账号在商户下次触发
// 授权事件之前，管理端左栏会是空的、`/inner/authorizer` 一律 404。老库 `wx_authorizer_info`
// 里这些字段全都现成，导过来即可，不必打微信。
//
// **权限集（func_ids）不在本命令范围内**：老库 `wx_authorization_func_info` 只有
// `id` + `tenant_id` + `func_info` 三列，**没有 appid**，唯一可能的关联是
// id == wx_authorization_info.id；而写入方那条路径（WxAuthorizationFuncInfoService
// .saveAuthorizationFuncInfo）新建时并没有把 id 设成 authorization_info 的 id，
// 且 Dao XML 里的表名与实体注释还差一个词（wx_authorization_func_info /
// wx_authorization_info_func_info）。关联不可靠，与其猜不如留空——权限集由后续走微信
// api_get_authorizer_info 的补拉命令负责。缺 func_ids 时管理端权限集页显示「—」，
// 不影响其它字段。
//
// [重要] 默认增量补齐、可安全重跑：本地已有非空 refresh_token / 已有账号信息的授权方一律跳过，
// 不覆盖。原因——切换后本服务已在轮换 refresh_token，若重跑导入用老库的陈旧值覆盖，且遇到微信
// 判定该值已失效，后果就是全量商户重新授权；账号信息同理，我们可能已经从授权事件拿到更新的了。
// 只有显式传 --force 才会覆盖已存在的记录。
func importLegacy(ctx context.Context, cfg *config.Config, db *sql.DB, ids *idgen.Generator, logger *slog.Logger, args []string) error {
	fs := flag.NewFlagSet("import-legacy", flag.ContinueOnError)
	schema := fs.String("schema", "", "老服务库的 schema 名（连接参数复用本服务配置）")
	dryRun := fs.Bool("dry-run", false, "只统计不写入")
	force := fs.Bool("force", false, "覆盖本地已存在的记录（默认跳过，仅补齐缺失，可安全重跑）")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *schema == "" {
		return fmt.Errorf("import-legacy: 必须指定 --schema")
	}

	legacy, err := sql.Open("mysql", legacyDSN(cfg.DB, *schema))
	if err != nil {
		return fmt.Errorf("import-legacy: 打开老库: %w", err)
	}
	defer func() { _ = legacy.Close() }() //nolint:errcheck // 只读连接，关闭错误无处可报

	if err := legacy.PingContext(ctx); err != nil {
		return fmt.Errorf("import-legacy: 连接老库 %s: %w", *schema, err)
	}

	repo := authorizer.NewRepository(db, ids)

	// 凭据先导：它不可再生，账号信息那趟失败了也不该拖累已经落地的凭据。
	// 因此两趟各自成段、各自先打印结果，第二趟报错时第一趟的成果仍然看得见。
	tokens, err := importLegacyTokens(ctx, legacy, repo, *dryRun, *force)
	if err != nil {
		return err
	}
	report(logger, "refresh_token", *schema, *dryRun, *force, tokens)

	profiles, err := importLegacyProfiles(ctx, legacy, repo, *dryRun, *force)
	if err != nil {
		return err
	}
	report(logger, "账号信息", *schema, *dryRun, *force, profiles)

	return nil
}

// report 打印一趟的结果。凭据本身绝不打日志，只报计数。
func report(logger *slog.Logger, what, schema string, dryRun, force bool, c importCounts) {
	logger.Info("import-legacy 完成", "what", what,
		"schema", schema, "dry_run", dryRun, "force", force,
		"scanned", c.scanned, "imported", c.imported, "skipped", c.skipped, "existing", c.existing)
	fmt.Printf("[%s] 扫描 %d 行，导入 %d 个授权方，跳过 %d 行（源数据为空），%d 个已存在被跳过（force=%v，dry-run=%v）\n",
		what, c.scanned, c.imported, c.skipped, c.existing, force, dryRun)
}

// importLegacyTokens 导 refresh_token。
func importLegacyTokens(ctx context.Context, legacy *sql.DB, repo *authorizer.Repository, dryRun, force bool) (importCounts, error) {
	var c importCounts

	// 老库表名来自 fast-wx-cms：wx_authorization_info 存授权 token。
	// 该表由 AbstractDataPropertyUKService 以 authorizer_appid 为唯一键维护
	// （refreshAccessToken 走 update 而非 insert），所以一个 appid 只有一行。
	const q = `SELECT authorizer_appid, authorizer_refresh_token
		FROM wx_authorization_info
		WHERE authorizer_refresh_token IS NOT NULL AND authorizer_refresh_token <> ''`

	rows, err := legacy.QueryContext(ctx, q)
	if err != nil {
		return c, fmt.Errorf("import-legacy: 查询老库 wx_authorization_info: %w", err)
	}
	defer rows.Close() //nolint:errcheck // 只读游标

	for rows.Next() {
		var appID, refreshToken string
		if err := rows.Scan(&appID, &refreshToken); err != nil {
			return c, fmt.Errorf("import-legacy: 扫描 wx_authorization_info 行: %w", err)
		}
		c.scanned++

		if appID == "" || refreshToken == "" {
			c.skipped++
			continue
		}

		if !force {
			// 默认不覆盖：本地已有非空 refresh_token，说明它已经在被本服务轮换，
			// 老库里的值只会更陈旧。跳过而非覆盖，才能让这条命令安全地重复执行。
			rec, err := repo.GetToken(ctx, appID)
			if err != nil && !errors.Is(err, authorizer.ErrNotFound) {
				return c, fmt.Errorf("import-legacy: 查询存量凭据 %s: %w", appID, err)
			}
			if err == nil && rec.RefreshToken != "" {
				c.existing++
				continue
			}
		}

		if dryRun {
			c.imported++
			continue
		}
		if err := repo.SaveRefreshToken(ctx, appID, refreshToken); err != nil {
			return c, fmt.Errorf("import-legacy: 写入凭据 %s: %w", appID, err)
		}
		c.imported++
	}
	if err := rows.Err(); err != nil {
		return c, fmt.Errorf("import-legacy: 遍历 wx_authorization_info: %w", err)
	}
	return c, nil
}

// legacyProfileRow 是老库 wx_authorizer_info 的一行。可空列一律用 Null* 接：
// 老库这些列没有 NOT NULL 约束，直接扫进 string 会在遇到 NULL 时整趟失败。
type legacyProfileRow struct {
	appID         string
	nickName      sql.NullString
	headImg       sql.NullString
	userName      sql.NullString
	alias         sql.NullString
	principalName sql.NullString
	serviceType   sql.NullInt64
	verifyType    sql.NullInt64
	isMiniProgram sql.NullInt64
	authStatus    sql.NullInt64
	firstAuthAt   sql.NullTime
	lastAuthAt    sql.NullTime
	unauthAt      sql.NullTime
}

// importLegacyProfiles 导账号信息。
func importLegacyProfiles(ctx context.Context, legacy *sql.DB, repo *authorizer.Repository, dryRun, force bool) (importCounts, error) {
	var c importCounts

	// 老库 wx_authorizer_info 存账号信息，唯一键同样是 authorizer_appid。
	// 只取本服务 authorizer 表用得上的列——老库那边还有 qrcode_url / signature /
	// business_bits 等，本服务的表里没有对应列，取了也没处放。
	const q = `SELECT authorizer_appid, nick_name, head_img, user_name, alias, principal_name,
		service_type_id, verify_type_id, is_mini_program,
		authorization_status, first_authorization_time, last_authorization_time, un_authorization_time
		FROM wx_authorizer_info
		WHERE authorizer_appid IS NOT NULL AND authorizer_appid <> ''`

	rows, err := legacy.QueryContext(ctx, q)
	if err != nil {
		return c, fmt.Errorf("import-legacy: 查询老库 wx_authorizer_info: %w", err)
	}
	defer rows.Close() //nolint:errcheck // 只读游标

	for rows.Next() {
		var r legacyProfileRow
		if err := rows.Scan(&r.appID, &r.nickName, &r.headImg, &r.userName, &r.alias,
			&r.principalName, &r.serviceType, &r.verifyType, &r.isMiniProgram,
			&r.authStatus, &r.firstAuthAt, &r.lastAuthAt, &r.unauthAt); err != nil {
			return c, fmt.Errorf("import-legacy: 扫描 wx_authorizer_info 行: %w", err)
		}
		c.scanned++

		if r.appID == "" {
			c.skipped++
			continue
		}

		if !force {
			// 判据用「有没有昵称」而不是「有没有这一行」：取消授权事件会由
			// SetAuthStatus 补建一条只有 appid 与状态的最小行，那种行正是该被填齐的。
			p, err := repo.GetProfile(ctx, r.appID)
			if err != nil && !errors.Is(err, authorizer.ErrNotFound) {
				return c, fmt.Errorf("import-legacy: 查询存量账号信息 %s: %w", r.appID, err)
			}
			if err == nil && p.NickName != "" {
				c.existing++
				continue
			}
		}

		if dryRun {
			c.imported++
			continue
		}

		profile, status, at := r.toProfile()
		// SaveProfile 刻意不碰 auth_status 与两个时间列（窄方法原则），
		// 所以状态要再走一次 SetAuthStatus——否则命中 update 分支时老库的
		// 「已取消」会被丢掉，界面上一个早就退出的账号仍显示已授权。
		if err := repo.SaveProfile(ctx, profile); err != nil {
			return c, fmt.Errorf("import-legacy: 写入账号信息 %s: %w", r.appID, err)
		}
		if err := repo.SetAuthStatus(ctx, r.appID, status, at); err != nil {
			return c, fmt.Errorf("import-legacy: 写入授权状态 %s: %w", r.appID, err)
		}
		c.imported++
	}
	if err := rows.Err(); err != nil {
		return c, fmt.Errorf("import-legacy: 遍历 wx_authorizer_info: %w", err)
	}
	return c, nil
}

// toProfile 把老库一行映射成本服务的账号信息，并给出授权状态与对应时刻。
//
// 取值对照（老库语义来自 fast-wx-cms 的 WxAuthorizerInfoService）：
//   - authorization_status 用的是 Constants.TRUE/FALSE，即 1/0，与本服务
//     AuthStatusAuthorized/AuthStatusUnauthorized 恰好同值，但仍显式映射，不靠巧合
//   - is_mini_program 1/0 → account_type 2/1；为 NULL 时留 0（未知），
//     不猜成公众号——猜错会让小程序账号在管理端少掉三个页签
//   - service_type_id / verify_type_id 就是微信下发的 id，与本服务同义
//   - func_ids / raw_info 老库没有可靠来源，留空（见 importLegacy 的说明）
func (r legacyProfileRow) toProfile() (*authorizer.Profile, int8, time.Time) {
	accountType := int8(0)
	if r.isMiniProgram.Valid {
		if r.isMiniProgram.Int64 == 1 {
			accountType = 2
		} else {
			accountType = 1
		}
	}

	p := &authorizer.Profile{
		AppID:         r.appID,
		AccountType:   accountType,
		NickName:      r.nickName.String,
		HeadImg:       r.headImg.String,
		UserName:      r.userName.String,
		Alias:         r.alias.String,
		PrincipalName: r.principalName.String,
		ServiceType:   int8(r.serviceType.Int64),
		VerifyType:    int8(r.verifyType.Int64),
	}

	// 老库没记状态时按已授权处理：能出现在 wx_authorizer_info 里就是授权过的，
	// 而误判成已取消会让管理端把一个正常账号标红。
	status := authorizer.AuthStatusAuthorized
	if r.authStatus.Valid && r.authStatus.Int64 == 0 {
		status = authorizer.AuthStatusUnauthorized
	}
	return p, status, r.statusTime(status)
}

// statusTime 取与状态对应的时刻。三列都为空时退回当前时间——
// SetAuthStatus 要写进 DATETIME(6)，零值 time.Time 会被 MySQL 拒收。
func (r legacyProfileRow) statusTime(status int8) time.Time {
	var candidates []sql.NullTime
	if status == authorizer.AuthStatusUnauthorized {
		candidates = []sql.NullTime{r.unauthAt, r.lastAuthAt, r.firstAuthAt}
	} else {
		candidates = []sql.NullTime{r.lastAuthAt, r.firstAuthAt}
	}
	for _, t := range candidates {
		if t.Valid && !t.Time.IsZero() {
			return t.Time
		}
	}
	return time.Now()
}
