package authorizer_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/idgen"
)

var errNoDB = errors.New("connector: 本用例不提供真实连接")

// failConnector 是一个永远连不上的 *sql.DB 连接器：任何真正访问数据库的调用都会立刻
// 拿到 errNoDB。这样既不需要真库，也能把「有没有碰 DB」变成可断言的事实——
// connects 记录了被要求建连的次数。
type failConnector struct{ connects int }

func (c *failConnector) Connect(context.Context) (driver.Conn, error) {
	c.connects++
	return nil, errNoDB
}

func (c *failConnector) Driver() driver.Driver { return nil }

// SetAuthStatus 的状态校验必须发生在任何 DB 访问之前：非法状态既不该白跑一次 SELECT，
// 也不该依赖真库才能被测到。本用例同时断言「报错」与「一次都没建连」。
func TestSetAuthStatusRejectsUnknownStatusBeforeTouchingDB(t *testing.T) {
	for _, status := range []int8{99, -1, 2} {
		conn := &failConnector{}
		repo := authorizer.NewRepository(sql.OpenDB(conn), nil)

		err := repo.SetAuthStatus(context.Background(), "wxappid001", status, time.Now())
		if err == nil {
			t.Fatalf("status=%d: 未知授权状态应报错，实际返回 nil", status)
		}
		if !strings.Contains(err.Error(), "未知授权状态") {
			t.Errorf("status=%d: 错误信息应点明未知状态，实际 %q", status, err.Error())
		}
		if conn.connects != 0 {
			t.Errorf("status=%d: 校验应在访问 DB 之前完成，实际建连 %d 次", status, conn.connects)
		}
	}
}

// 已知状态不该被 default 分支拦下。判据是「它走到了 DB 访问」——
// 即拿到的是连接错误而不是状态校验错误。少写一个 case 会让本用例变红。
func TestSetAuthStatusAcceptsKnownStatuses(t *testing.T) {
	for _, status := range []int8{authorizer.AuthStatusAuthorized, authorizer.AuthStatusUnauthorized} {
		conn := &failConnector{}
		repo := authorizer.NewRepository(sql.OpenDB(conn), nil)

		err := repo.SetAuthStatus(context.Background(), "wxappid001", status, time.Now())
		if err == nil {
			t.Fatalf("status=%d: 无真实连接时应报连接错误，实际返回 nil", status)
		}
		if strings.Contains(err.Error(), "未知授权状态") {
			t.Errorf("status=%d: 已知状态被状态校验拒绝了：%v", status, err)
		}
		if conn.connects == 0 {
			t.Errorf("status=%d: 已知状态应放行到 DB 访问，实际一次都没建连", status)
		}
	}
}

// ---------------------------------------------------------------------------
// 最小假驱动：不引入 sqlmock 之类的 mock 框架（项目规则禁止），只实现本文件用到的
// QueryContext / ExecContext，把「repository 到底发了哪条语句、带了哪些参数」
// 变成可断言的事实。没有它，「行不存在时是补建还是报错」这条分支根本无法被单测覆盖。
// ---------------------------------------------------------------------------

// profileColumns 与 GetProfile 的 SELECT 列顺序一一对应。
var profileColumns = []string{
	"id", "appid", "account_type", "nick_name", "head_img", "user_name", "alias",
	"principal_name", "service_type", "verify_type", "func_ids", "raw_info",
	"auth_status", "authorized_at", "unauthorized_at", "created_at", "updated_at",
}

// appIDColumns 对应 ListAppIDs / ListAppIDsWithRefreshToken 的单列 appid 查询结果。
var appIDColumns = []string{"appid"}

type stubExec struct {
	query string
	args  []driver.Value
}

// stubDB 既是 driver.Connector 又是本用例的断言载体。
// profileRows 为空表示「该 appid 在 authorizer 表里没有行」——正是存量迁移后的真实状态。
// appIDRows 供 ListAppIDs / ListAppIDsWithRefreshToken 这类不带参数的单列 appid 查询使用，
// 与带一个 appid 参数的 GetProfile 查询按参数个数区分（见 QueryContext）。
type stubDB struct {
	profileRows [][]driver.Value
	appIDRows   [][]driver.Value
	queries     []string
	execs       []stubExec
}

func (d *stubDB) Connect(context.Context) (driver.Conn, error) { return &stubConn{d: d}, nil }
func (d *stubDB) Driver() driver.Driver                        { return nil }

type stubConn struct{ d *stubDB }

func (c *stubConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("stub: 本用例不走 Prepare")
}
func (c *stubConn) Close() error              { return nil }
func (c *stubConn) Begin() (driver.Tx, error) { return nil, errors.New("stub: 本用例不走事务") }

func (c *stubConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.d.queries = append(c.d.queries, query)
	// GetProfile 带一个 appid 参数查整行账号信息（17 列）；ListAppIDs /
	// ListAppIDsWithRefreshToken 不带参数、只查单列 appid。按参数个数区分两种
	// 查询形状，让返回的列数与生产代码的 Scan 目标个数一致，否则会误报「列数不符」。
	if len(args) == 0 {
		return &stubRows{columns: appIDColumns, rows: c.d.appIDRows}, nil
	}
	return &stubRows{columns: profileColumns, rows: c.d.profileRows}, nil
}

func (c *stubConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	vals := make([]driver.Value, len(args))
	for i, a := range args {
		vals[i] = a.Value
	}
	c.d.execs = append(c.d.execs, stubExec{query: query, args: vals})
	return driver.RowsAffected(1), nil
}

type stubRows struct {
	columns []string
	rows    [][]driver.Value
	i       int
}

func (r *stubRows) Columns() []string { return r.columns }
func (r *stubRows) Close() error      { return nil }
func (r *stubRows) Next(dest []driver.Value) error {
	if r.i >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.i])
	r.i++
	return nil
}

// seqCounter 是 idgen.Counter 的最小实现：从 1 开始顺序发号。
type seqCounter struct{ n int64 }

func (c *seqCounter) Incr(context.Context, string) (int64, error) {
	c.n++
	return c.n, nil
}

func newStubRepo(d *stubDB) *authorizer.Repository {
	return authorizer.NewRepository(sql.OpenDB(d), idgen.New(&seqCounter{}, 1, 1))
}

// 参数下标与 insertStatusOnlyProfile 的 INSERT 列顺序对应。
const (
	argAppID          = 1
	argAuthStatus     = 12
	argAuthorizedAt   = 13
	argUnauthorizedAt = 14
)

// [重要] 这是 I2 的回归用例。存量账号只有 authorizer_token 行、没有 authorizer 行；
// 取消授权事件到达时若 SetAuthStatus 报 ErrNotFound，管线会把事件标成 failed，
// 而 /wx 对微信恒返 success（不重推）、幂等键还会拦掉重推——「已取消」这个事实
// 将永远无处存放。所以必须补建一条只有状态的最小行。
func TestSetAuthStatusInsertsStatusOnlyRowWhenProfileMissing(t *testing.T) {
	d := &stubDB{} // profileRows 为空 = authorizer 表里查不到这个 appid
	repo := newStubRepo(d)

	at := time.Date(2026, 8, 14, 10, 30, 0, 0, time.UTC)
	if err := repo.SetAuthStatus(context.Background(), "wxauth001", authorizer.AuthStatusUnauthorized, at); err != nil {
		t.Fatalf("SetAuthStatus() error = %v, want nil（账号信息行缺失时必须补建，不能报错）", err)
	}

	// 先查后写：项目禁止 ON DUPLICATE KEY UPDATE / REPLACE INTO，补建必须建立在一次查重之上。
	if len(d.queries) != 1 || !strings.Contains(d.queries[0], "FROM authorizer WHERE appid") {
		t.Fatalf("应先查存在性再写入，实际查询 = %v", d.queries)
	}
	if len(d.execs) != 1 {
		t.Fatalf("执行了 %d 条写语句, want 1（补建一行）: %+v", len(d.execs), d.execs)
	}
	got := d.execs[0]
	if !strings.Contains(got.query, "INSERT INTO authorizer") {
		t.Fatalf("语句应为 INSERT，实际 %q", got.query)
	}
	if got.args[argAppID] != "wxauth001" {
		t.Fatalf("appid = %v, want wxauth001", got.args[argAppID])
	}
	if got.args[argAuthStatus] != int64(authorizer.AuthStatusUnauthorized) {
		t.Fatalf("auth_status = %v, want %d", got.args[argAuthStatus], authorizer.AuthStatusUnauthorized)
	}
	// 取消授权只写 unauthorized_at，authorized_at 必须留空——否则会凭空捏造一个授权时间。
	if got.args[argAuthorizedAt] != nil {
		t.Fatalf("authorized_at = %v, want nil", got.args[argAuthorizedAt])
	}
	gotAt, ok := got.args[argUnauthorizedAt].(time.Time)
	if !ok || !gotAt.Equal(at) {
		t.Fatalf("unauthorized_at = %v, want 事件时间 %v", got.args[argUnauthorizedAt], at)
	}
}

// 补建重新授权状态时写的是 authorized_at，不是 unauthorized_at——两个时间列各自独立。
func TestSetAuthStatusInsertedRowUsesAuthorizedAtForAuthorized(t *testing.T) {
	d := &stubDB{}
	repo := newStubRepo(d)

	at := time.Date(2026, 8, 14, 11, 0, 0, 0, time.UTC)
	if err := repo.SetAuthStatus(context.Background(), "wxauth002", authorizer.AuthStatusAuthorized, at); err != nil {
		t.Fatalf("SetAuthStatus() error = %v", err)
	}
	if len(d.execs) != 1 {
		t.Fatalf("执行了 %d 条写语句, want 1", len(d.execs))
	}
	got := d.execs[0]
	if got.args[argAuthStatus] != int64(authorizer.AuthStatusAuthorized) {
		t.Fatalf("auth_status = %v, want %d", got.args[argAuthStatus], authorizer.AuthStatusAuthorized)
	}
	if got.args[argUnauthorizedAt] != nil {
		t.Fatalf("unauthorized_at = %v, want nil", got.args[argUnauthorizedAt])
	}
	gotAt, ok := got.args[argAuthorizedAt].(time.Time)
	if !ok || !gotAt.Equal(at) {
		t.Fatalf("authorized_at = %v, want %v", got.args[argAuthorizedAt], at)
	}
}

// 账号信息行已存在时走 UPDATE，绝不能变成 INSERT——否则会撞唯一键，
// 且「补建」这条降级路径不该吞掉正常路径。
func TestSetAuthStatusUpdatesWhenProfileExists(t *testing.T) {
	now := time.Now()
	d := &stubDB{profileRows: [][]driver.Value{{
		int64(42), "wxauth003", int64(2), "昵称", "", "", "", "",
		int64(0), int64(0), nil, nil,
		int64(authorizer.AuthStatusAuthorized), nil, nil, now, now,
	}}}
	repo := newStubRepo(d)

	at := time.Date(2026, 8, 14, 12, 0, 0, 0, time.UTC)
	if err := repo.SetAuthStatus(context.Background(), "wxauth003", authorizer.AuthStatusUnauthorized, at); err != nil {
		t.Fatalf("SetAuthStatus() error = %v", err)
	}
	if len(d.execs) != 1 {
		t.Fatalf("执行了 %d 条写语句, want 1", len(d.execs))
	}
	got := d.execs[0]
	if !strings.Contains(got.query, "UPDATE authorizer") {
		t.Fatalf("已有行应走 UPDATE，实际 %q", got.query)
	}
	// UPDATE 参数顺序：status, at, now, id
	if got.args[0] != int64(authorizer.AuthStatusUnauthorized) {
		t.Fatalf("auth_status = %v", got.args[0])
	}
	if got.args[3] != int64(42) {
		t.Fatalf("WHERE id = %v, want 42（应更新查出来的那一行）", got.args[3])
	}
}

// ---------------------------------------------------------------------------
// I2 事故的判据回归：sync-authorizers 曾经把 ListAppIDs（查 authorizer 账号信息表）
// 当成「本地认不认这个授权方」的判据。存量迁移 import-legacy 只写 authorizer_token，
// 按规定顺序上线后 authorizer 表 0 行——对账把全部存量商户误判成「需要重新授权」，
// 而 refresh_token 不可再生（微信不提供查询接口），这正是全项目要避免的唯一结局。
// 修复后 sync-authorizers 改用 ListAppIDsWithRefreshToken（查 authorizer_token 凭据表）。
// 下面三个用例钉死这两个方法各自读哪张表、带什么过滤，防止「两个 List 方法看着
// 像，合并一下」这类重构把判据悄悄换回错的那张表——事故发生在接线之下、SQL 本身，
// 单靠「调的是哪个方法」这层变异验证盖不住。
// ---------------------------------------------------------------------------

// ListAppIDsWithRefreshToken 是权威判据：必须查 authorizer_token 凭据表，且必须带
// refresh_token 非空过滤——少了这个过滤，空串（历史脏数据/占位行）会被当成「有凭据」，
// 同样会把本该重新授权的商户漏判为「不需要」。
func TestListAppIDsWithRefreshTokenQueriesTokenTableWithNonEmptyFilter(t *testing.T) {
	d := &stubDB{appIDRows: [][]driver.Value{{"wxappid001"}}}
	repo := newStubRepo(d)

	got, err := repo.ListAppIDsWithRefreshToken(context.Background())
	if err != nil {
		t.Fatalf("ListAppIDsWithRefreshToken() error = %v", err)
	}
	if len(got) != 1 || got[0] != "wxappid001" {
		t.Fatalf("got = %v, want [wxappid001]", got)
	}

	if len(d.queries) != 1 {
		t.Fatalf("发出了 %d 条查询, want 1: %v", len(d.queries), d.queries)
	}
	q := d.queries[0]
	if !strings.Contains(q, "FROM authorizer_token") {
		t.Fatalf("应查凭据表 authorizer_token，实际语句 = %q", q)
	}
	if !strings.Contains(q, "refresh_token") || !strings.Contains(q, "<> ''") {
		t.Fatalf("应带 refresh_token 非空过滤，实际语句 = %q", q)
	}
}

// ListAppIDs 只是「有凭据但缺账号信息」的补拉线索，绝不能被误用为主判据——
// 它必须查的是 authorizer 账号信息表，不是凭据表 authorizer_token。
func TestListAppIDsQueriesAuthorizerProfileTable(t *testing.T) {
	d := &stubDB{appIDRows: [][]driver.Value{{"wxappid002"}}}
	repo := newStubRepo(d)

	got, err := repo.ListAppIDs(context.Background())
	if err != nil {
		t.Fatalf("ListAppIDs() error = %v", err)
	}
	if len(got) != 1 || got[0] != "wxappid002" {
		t.Fatalf("got = %v, want [wxappid002]", got)
	}

	if len(d.queries) != 1 {
		t.Fatalf("发出了 %d 条查询, want 1: %v", len(d.queries), d.queries)
	}
	q := d.queries[0]
	if !strings.Contains(q, "FROM authorizer") || strings.Contains(q, "authorizer_token") {
		t.Fatalf("应查账号信息表 authorizer（且不是 authorizer_token），实际语句 = %q", q)
	}
}

// 两个方法绝不能被「合并一下」重构成同一条语句：一旦合并，两者就共享同一个判据，
// 直接复现「凭据表尚有数据、但因为查错表而误判成 0」那次事故的根因。
func TestListAppIDsAndListAppIDsWithRefreshTokenUseDifferentStatements(t *testing.T) {
	dToken := &stubDB{appIDRows: [][]driver.Value{{"wxappid001"}}}
	if _, err := newStubRepo(dToken).ListAppIDsWithRefreshToken(context.Background()); err != nil {
		t.Fatalf("ListAppIDsWithRefreshToken() error = %v", err)
	}

	dProfile := &stubDB{appIDRows: [][]driver.Value{{"wxappid002"}}}
	if _, err := newStubRepo(dProfile).ListAppIDs(context.Background()); err != nil {
		t.Fatalf("ListAppIDs() error = %v", err)
	}

	if dToken.queries[0] == dProfile.queries[0] {
		t.Fatalf("两个方法发出了同一条语句，判据已被合并: %q", dToken.queries[0])
	}
}

// ---------------------------------------------------------------------------
// scanProfileRow 的 JSON 列验证：GetProfile 与 ListProfiles 共用的行扫描逻辑
// 抽出后，func_ids / raw_info 两个 JSON 列从未被真正 json.Unmarshal 过——
// 既有 8 个测试里唯一碰到这两列的 fixture 传的是 nil, nil，只走了「长度为 0
// 跳过解析」这条分支。下面四个用例把正常路径、NULL、坏 JSON、无行四种情形
// 全部钉死，专门盯 JSON 列与 rowScanner 统一接口这两处最容易在重构中出错的地方。
// ---------------------------------------------------------------------------

// 正常路径：func_ids 是合法 JSON 数组，raw_info 是原始字节快照，两者都应被
// 正确解析/保留，其余关键字段一并核对。
func TestGetProfileParsesFuncIDsAndRawInfo(t *testing.T) {
	now := time.Now()
	rawInfo := []byte(`{"nick_name":"测试号"}`)
	d := &stubDB{profileRows: [][]driver.Value{{
		int64(42), "wxauth010", int64(2), "测试号", "http://head.img", "gh_test010", "alias010",
		"主体名称", int64(1), int64(0), []byte("[1,2,4,15]"), rawInfo,
		int64(authorizer.AuthStatusAuthorized), now, nil, now, now,
	}}}
	repo := newStubRepo(d)

	p, err := repo.GetProfile(context.Background(), "wxauth010")
	if err != nil {
		t.Fatalf("GetProfile() error = %v", err)
	}
	if p.AppID != "wxauth010" {
		t.Fatalf("AppID = %q, want wxauth010", p.AppID)
	}
	if p.AccountType != 2 {
		t.Fatalf("AccountType = %d, want 2", p.AccountType)
	}
	if p.NickName != "测试号" {
		t.Fatalf("NickName = %q, want 测试号", p.NickName)
	}
	if p.AuthStatus != authorizer.AuthStatusAuthorized {
		t.Fatalf("AuthStatus = %d, want %d", p.AuthStatus, authorizer.AuthStatusAuthorized)
	}
	wantFuncIDs := []int{1, 2, 4, 15}
	if len(p.FuncIDs) != len(wantFuncIDs) {
		t.Fatalf("FuncIDs = %v, want %v", p.FuncIDs, wantFuncIDs)
	}
	for i, v := range wantFuncIDs {
		if p.FuncIDs[i] != v {
			t.Fatalf("FuncIDs[%d] = %d, want %d", i, p.FuncIDs[i], v)
		}
	}
	if string(p.RawInfo) != string(rawInfo) {
		t.Fatalf("RawInfo = %s, want %s（应是原始字节快照）", p.RawInfo, rawInfo)
	}
}

// func_ids / raw_info 两列为 NULL 时不应报错：FuncIDs 应保持空（未追加任何元素），
// RawInfo 应为 nil——不能凭空产生字节。
func TestGetProfileHandlesNullFuncIDsAndRawInfo(t *testing.T) {
	now := time.Now()
	d := &stubDB{profileRows: [][]driver.Value{{
		int64(43), "wxauth011", int64(1), "昵称011", "", "", "",
		"", int64(0), int64(0), nil, nil,
		int64(authorizer.AuthStatusAuthorized), now, nil, now, now,
	}}}
	repo := newStubRepo(d)

	p, err := repo.GetProfile(context.Background(), "wxauth011")
	if err != nil {
		t.Fatalf("GetProfile() error = %v, want nil（NULL 的 func_ids/raw_info 不应报错）", err)
	}
	if len(p.FuncIDs) != 0 {
		t.Fatalf("FuncIDs = %v, want 空", p.FuncIDs)
	}
	if p.RawInfo != nil {
		t.Fatalf("RawInfo = %v, want nil（列为 NULL 时不应凭空产生字节）", p.RawInfo)
	}
}

// func_ids 是非法 JSON 时必须报错，锁住 scanProfileRow 的错误路径不被静默吞掉。
func TestGetProfileFuncIDsInvalidJSONReturnsError(t *testing.T) {
	now := time.Now()
	d := &stubDB{profileRows: [][]driver.Value{{
		int64(44), "wxauth012", int64(1), "昵称012", "", "", "",
		"", int64(0), int64(0), []byte("{not json}"), nil,
		int64(authorizer.AuthStatusAuthorized), now, nil, now, now,
	}}}
	repo := newStubRepo(d)

	if _, err := repo.GetProfile(context.Background(), "wxauth012"); err == nil {
		t.Fatalf("GetProfile() error = nil, want 非 nil（func_ids 非法 JSON 应报错）")
	}
}

// 无行时仍应返回 ErrNotFound：scanProfileRow 用同一个 rowScanner 接口同时服务
// *sql.Row（GetProfile）与 *sql.Rows（ListProfiles），而两者无行时行为不同——
// *sql.Row.Scan 在无行时直接返回 sql.ErrNoRows，*sql.Rows 靠 Next() 判断。
// 统一得不对会悄悄破坏 GetProfile 的 ErrNotFound 语义。
func TestGetProfileReturnsErrNotFoundWhenNoRows(t *testing.T) {
	d := &stubDB{} // profileRows 为空 = 查不到这个 appid
	repo := newStubRepo(d)

	_, err := repo.GetProfile(context.Background(), "wxauth013")
	if !errors.Is(err, authorizer.ErrNotFound) {
		t.Fatalf("GetProfile() error = %v, want ErrNotFound", err)
	}
}
