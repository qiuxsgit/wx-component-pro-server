# 数据库规范

- MySQL 8.0。使用 `database/sql` + `go-sql-driver/mysql` 驱动——**无 ORM**。
- 所有表：`ENGINE=InnoDB`、`CHARSET=utf8mb4`、`COLLATE=utf8mb4_unicode_ci`。
- **[重要] 禁止使用外键约束**：DDL 中不得声明 `FOREIGN KEY` / `REFERENCES`。参照完整性与级联删除一律由应用层（service/repository）保证，仅按需建索引。
- 查询写成 repository 方法里的纯 SQL，不用 query builder 或 ORM。
- DSN 始终带 `parseTime=true`，确保 `time.Time` 扫描正确。

## 主键策略

**所有表**主键统一由 **Redis idgen** 在 INSERT 前生成，`BIGINT NOT NULL`，DDL **不**声明 `AUTO_INCREMENT`（管理/配置表也不再自增）。

**[重要] 主键用有符号 `BIGINT`，禁止 `UNSIGNED`**：负数区间预留给系统预置/特殊语义记录
（如 `-1` = 系统内置默认行）。idgen 只发**正数**，`0` 不使用。加 `UNSIGNED` 会把这段预留区堵死，
且 Go 侧 `uint64` 与 `database/sql`、JSON 反序列化的互操作也更别扭——统一用 `int64`。

- Repository 持有注入的 `*idgen.Generator`（字段 `ids`），不在 repo 内 `idgen.New`——由 `router.New` / `admin-cli` 构造一个共享实例注入。
- 取号+插入用 `ids.Insert(ctx, "<realTable>", func(id int64) error { ... })`：闭包里设 `x.ID = id` 并执行 `INSERT`。key 命名 `wxcp:idseq:<realTable>`（真实表名，非逻辑简称）。
- ID 公式 `id = offset + (raw-1)*step`，`raw = INCR("wxcp:idseq:<table>")`；默认 `offset=1,step=1` 即 `1,2,3…`。实例级 `IDGEN_OFFSET`/`IDGEN_STEP` 为未来多 Redis 分段打底。
- **自愈** `IDGEN_HEAL`（默认关闭）：仅 PRIMARY 主键冲突（`idgen.IsPKConflict`）触发——查 `MAX(id)`、按车道算下一号、`cache.Raise` 抬升计数器、有界重试；其它唯一键冲突（如 `appid`/`name`）原样冒泡，沿用各 repo 既有错误映射。关闭时主键冲突直接报清晰错误。
- 事务内多表插入（如授权回调一次落 `authorizers` + `authorizer_funcinfo`）：用 `ids.Next` 预取号，事务失败若是 PRIMARY 冲突且自愈开启，则 `ids.Heal` 涉及各表后整体重试。

```go
// 示例：业务/配置表统一取号-插入
func (r *Repository) Insert(ctx context.Context, a *Authorizer) error {
    return r.ids.Insert(ctx, "authorizers", func(id uint64) error {
        a.ID = id
        _, err := r.db.ExecContext(ctx,
            `INSERT INTO authorizers (id, appid, nick_name, ...) VALUES (?, ?, ?, ...)`,
            a.ID, a.AppID, a.NickName, ...)
        return err
    })
}
```

## [重要] 时间序查询禁用 id 排序
业务域表主键由 Redis INCR 生成，**不保证连续或单调递增**，禁止用 `ORDER BY id` 表达时间先后。
- ✅ 按时间排序用 `created_at`（如授权事件流水、消息推送流水）
- ❌ `ORDER BY id`（补号/跨实例后会错序）
- 同一逻辑批次多行易落同一秒：`created_at` 用 `DATETIME(6)` 微秒精度，顺序写入天然递增避免撞车

## rows.Close 模式

```go
rows, err := r.db.QueryContext(ctx, query, args...)
if err != nil {
    return nil, fmt.Errorf("domain.Method: %w", err)
}
defer rows.Close() //nolint:errcheck // read-only cursor
for rows.Next() {
    // scan ...
}
if err := rows.Err(); err != nil {
    return nil, fmt.Errorf("domain.Method rows: %w", err)
}
```

## [重要] 禁止 `INSERT ... ON DUPLICATE KEY UPDATE`

本项目**一律禁止**使用 `ON DUPLICATE KEY UPDATE`（以及 `REPLACE INTO`）。写入统一走**先查后写**：

1. 先 `Get`/`FindX` 查存在性
2. 存在 → `UPDATE`（**不取号**，避免白烧 id）
3. 不存在 → `ids.Insert` 取号 `INSERT`
4. 并发下两个实例可能同时判定"不存在"，后到者会撞唯一键：**捕获该唯一键冲突后回查并转 UPDATE**，不向上报错

理由：`ON DUPLICATE KEY UPDATE` 必须在语句执行前就把 id 准备好，命中更新分支时那个号就废了；
且它把"新增"和"更新"两种语义糊在一条语句里，读代码时看不出实际发生了什么。

```go
existing, err := r.Get(ctx, uk)
switch {
case err == nil:
    return r.update(ctx, existing, x)          // 不取号
case !errors.Is(err, ErrNotFound):
    return fmt.Errorf("domain.Upsert 查重: %w", err)
}
err = r.ids.Insert(ctx, "<table>", func(id int64) error { /* INSERT */ })
if database.IsDuplicateKey(err, "uk_xxx") {    // 并发插入撞键 → 转 UPDATE
    existing, err = r.Get(ctx, uk)
    ...
}
```

## UPDATE 判断"不存在"禁用 RowsAffected

**[重要]** 判断 UPDATE 是否命中记录，禁止用 `sql.Result.RowsAffected()==0`：
go-sql-driver/mysql 默认返回"已变更"而非"已匹配"行数，原值保存（无字段变化）
会返回 0，导致误报 ErrNotFound。

- ✅ UPDATE 前先 `GetByID`/`FindX` 做存在性检查
- ❌ `if n, _ := res.RowsAffected(); n == 0 { return ErrNotFound }`
- 授权方 token 刷新这类"新旧值可能相同"的更新尤其容易踩（同一 token 重复写入 → 0 行变更）

## 区分重复键冲突属于哪个唯一键

**[重要]** MySQL 重复键错误码 `1062` **不区分**是哪个唯一键（PRIMARY 还是业务唯一键如 `uk_authorizers_appid`）。
要靠错误**消息里的 key 名**判定，禁止把任意 1062 当成某个业务唯一键冲突——否则会吞掉真实主键冲突。

- ✅ 判主键冲突：错误消息含 `PRIMARY`（用 `idgen.IsPKConflict(err)`）
- ✅ 判业务唯一键冲突：消息含该索引名（如 `uk_authorizers_appid`），再映射 `ErrXxxExists`
- ❌ `if myErr.Number == 1062 { return ErrAppIDExists }`（未看 key 名，主键冲突会被误判）

## 迁移脚本（`sqls/`）

DDL 放在 `.sql` 文件里，**不用** ORM 迁移系统。版本切分由**归档**动作产生，与部署解耦
（本仓库固定发 master 的 HEAD，不打 tag、没有「发版」这个时点）。

- `sqls/develop/develop.sql`——**只放上次归档之后新增的 DDL**，对存量库整份跑即可。**所有新 DDL 追加到该文件**。
- `sqls/release/v<version>.sql`——已冻结脚本，永不修改。
- `sqls/full/v<version>.sql`——该版本的完整 schema，**新装**在空库上执行一次即可；由归档脚本按「上一版完整脚本 + 本版增量」拼接生成，永不手改。存量库升级仍用 `release/` 增量。
- 归档时：将 `develop/develop.sql` 固化为 `release/v<version>.sql`，随后把它重置为占位进入下一轮
  （由 **`/sql-archive`** 技能完成；版本号从 `release/` 下已有文件名推导，不读 git tag）。
- **[重要] 归档 ≠ 已上线**：冻结只是挪文件并标版本号，目标库执行与否要另行确认。
