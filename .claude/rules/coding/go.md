# Go 编码规范

> 质量门控：`gofmt -l .`（必须无输出）、`go vet ./...`、`golangci-lint run` 三项零问题，
> 方可提交/标记完成。**[重要]** golangci-lint 实测不拦 import 顺序等 gofmt 问题，
> gofmt 必须单独跑。

## 命名

- 包名：短、小写、无下划线（`component`、`authorizer`、`middleware`、`config`）
- 导出类型/函数：`PascalCase`；非导出：`camelCase`
- 文件名：`lowercase.go`（`handler.go`、`service.go`、`repository.go`、`model.go`）
- 错误：哨兵 `ErrNotFound` / `ErrUnauthorized`，或带 `Error()` 方法的具名类型

## 错误处理

- 不得用 `_` 丢弃错误，除非有注释说明是刻意为之（例：`_ = f.Close() //nolint:errcheck // 只读句柄，关闭失败无后果`）
  - **范围：只约束生产代码**（非 `_test.go` 文件）。测试里 `if _, ok, _ := c.Get(ctx, k); ok {...}` 这类
    「只关心其中一个返回值」是 Go 惯用写法，不要求注释——强制加只会制造噪声。评审不应就此提 finding。
- 用上下文包装：`fmt.Errorf("authorizer.Create: %w", err)`
- Handler 负责把 domain 错误翻译为状态语义码，错误响应一律走 httpx 助手，不得手写裸 JSON 错误体。HTTP 状态恒为 200，真实码进信封 `code`
  - 客户端错误（400/401/404/429）：`httpx.ErrorL(c, status, code, msgKey)`
  - 服务端意外失败（500）：`httpx.Fail(c, http.StatusInternalServerError, msgKey, err)`——**必须**传入真实 `err`，由 Fail 记录 slog.Error（含 `request_id`），禁止用 ErrorL 丢掉 err
  - **例外**：微信平台回调（授权事件推送 / 消息与事件推送）不套信封，见 `CLAUDE.md > API Conventions`
- **service 层不得 import `net/http` 或 `github.com/gin-gonic/gin`**
- 请求绑定用 `c.ShouldBindJSON(&req)`，绑定失败返回 `400` 并附错误详情

## 日志

- 用 `log/slog`（stdlib，Go 1.21+）；生产路径禁止 `fmt.Println`
- `Info` 记录请求生命周期，`Error` 记录意外失败，`Debug` 记录详细追踪
- **[重要] 禁止把微信凭据打进日志**：`component_access_token`、`authorizer_access_token`、
  `authorizer_refresh_token`、`component_verify_ticket`、`AppSecret`、`EncodingAESKey` 一律脱敏
  （只打前 4 位 + 长度，或干脆不打）。这些值一旦落进日志文件即等同泄露。

## Context

- 所有执行 I/O 的函数（DB 查询、缓存操作、HTTP 调用、微信 API 调用）第一参数必须是 `context.Context`

## 接口隔离

- Service 依赖 Repository 接口而非具体实现，便于测试时替换为 fake
- 微信开放平台 HTTP 调用同样收在接口后（如 `WxClient` 接口），测试用 fake 返回固定报文，**禁止**在单测里真打微信服务器

## 测试

- 业务逻辑用表驱动测试（table-driven）
- 用 fake/stub 实现接口——不引入 mock 框架
- 集成测试（DB、HTTP）放在 `_test` 包并加 `//go:build integration` 构建标签
- 运行集成测试：`go test -tags integration ./...`

## 格式

- 强制 `gofmt`（golangci-lint 不拦，须单独跑 `gofmt -l .`），禁止提交未格式化代码
- import 分组：stdlib → external → internal，组间空行分隔

## [重要] 运维 CLI 一律进 `cmd/admin-cli`

所有一次性脚本、运维工具、数据回填命令统一作为 `cmd/admin-cli` 子命令，**禁止新建独立 `cmd/<name>/main.go` 二进制**。原因：少一个部署产物、共用 `.env` 与 `db/cache/idGen` 装配、与既有子命令模式一致。
- ✅ `admin-cli backfill-foo` —— 在 `cmd/admin-cli/main.go` 加 `case "backfill-foo": return backfillFoo(ctx, db, idGen, args)`
- ❌ 新建 `cmd/migrate-foo/main.go` 独立二进制
- 子命令实现复用 `run()` 已构造的 `db / mc / idGen / logger`，不要在子命令里重复 `config.Load`
