# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project Overview

**wx-component-pro-server** — 微信开放平台**第三方平台（服务商）**服务，Go 实现，**仅支持单服务商模式**。
职责：服务商票据/令牌管理、授权链路、回调收验签解密、代小程序开发（提交/审核/发布）。

**能力全集与实施阶段见父工作区 `docs/capability-inventory.md`，设计见 `docs/superpowers/specs/`——动手前必读。**

**边界**：本服务提供微信服务商通道、租户和平台账号会话、成员权限、授权方归属、模板可见性和操作审计。授权方终端用户体系、业务邀请关系、返利和业务会话归下游服务。
`code2session` 返回 `openid`/`unionid`/`session_key`。

## AI 提示词管理（强制）

所有模型指令必须可由管理端编辑。公共规则、输出约定、示例、工具和参数说明、识图、反问等场景指令一律从数据库配置读取。初始内容通过数据库种子提供。禁止在代码中写死指令、追加固定文案或内置默认提示词，必需配置缺失时停止调用并提示补齐。

服务端只按配置组装提示词和动态上下文。工具签名、结构化字段、权限与结果校验由代码负责。新任务读取最新配置，在途任务沿用原快照。

## Development Commands

**Go 版本：1.25.7**（`go.mod` 的 `go` 指令按此声明；本机工具链更高时由 Go 自行兼容）。

```bash
go run ./cmd/server            # Run server (dev)
go build -o bin/server ./cmd/server
go mod tidy
gofmt -l .                     # Format check（必须无输出；golangci-lint 不 catch gofmt 问题）
go vet ./...
golangci-lint run
go test ./...
go test -tags integration ./...
```

**Quality gate**：`gofmt -l .`（必须无输出）+ `go vet ./...` + `golangci-lint run` 三项零问题，方可提交/标记完成。

## Project Structure

```
wx-component-pro-server/
├── cmd/
│   ├── server/main.go        # 入口：装配 config/DB/cache/router，优雅关闭
│   └── admin-cli/main.go     # 运维 CLI（所有一次性脚本进这里，禁止新建独立二进制）
├── internal/
│   ├── <domain>/             # 业务域，四文件分层（见下）
│   ├── cache/                # Cache 接口 + local/redis 实现 + 分布式锁
│   ├── config/               # 环境变量装载 + DSN 组装 + slog 初始化
│   ├── database/             # MySQL 连接池
│   ├── httpx/                # 响应助手（标准信封 + inner 信封）
│   ├── middleware/           # RequestID / Recovery / AccessLog
│   └── router/               # 路由注册（router.New 装配依赖 → 路由）
├── pkg/                      # 可复用库：wxopen(微信客户端) · wxcrypto(加解密)
└── sqls/
    ├── develop/develop.sql   # 开发期唯一累积 DDL（发布时冻结进 release/）
    ├── release/              # 已冻结的增量脚本，存量库按版本升级用
    └── full/                 # 每版完整 schema，新装在空库上用
```

每个业务域固定分层：`handler.go`（Gin 收发）→ `service.go`（业务）→ `repository.go`（纯 SQL）→ `model.go`（结构体）。

访问密钥协议、主键取号和凭据加密使用 `gitee.com/qiuxsgit/wx-component-pro-common` 的 `accesskey`、`idgen` 和 `secretbox`。服务商负责权限、存储及防重放，依赖版本由 `go.mod` 固定。

## Architecture Principles

- **依赖方向**：handler → service → repository。不跳层、不反向 import。
- **无全局状态**：DB / cache / config / logger 一律构造器注入。
- **边界处用接口**：service 依赖 repository 接口；微信 HTTP 调用也收在接口后，测试用 fake，**禁止单测真打微信服务器**。
- **Context everywhere**：所有做 I/O 的函数第一参数是 `context.Context`。
- **避免循环依赖**：签发 token 本身要调微信，故 `pkg/wxopen` 分两层——裸 `Client`（token 当参数）供签发 token 用，
  注入 `TokenProvider` 接口的 facade 供业务用。`wxopen` 不 import 任何 `internal/` 包。

## Configuration

基础设施配置（DB / Redis / 端口 / 日志）走**环境变量**，本地 `.env`（gitignored），永不提交。

**[重要] 服务商四件套不走环境变量**（2026-08-15 起，原来的 `COMPONENT_APPID` /
`COMPONENT_APP_SECRET` / `COMPONENT_TOKEN` / `COMPONENT_ENCODING_AES_KEY` **已删除**）：
首次启动时服务进入未初始化状态，走 `/setup` 向导填写，其中三项密钥以 AES-256-GCM 加密存进
单行表 `system_config`，`component_appid` 明文存。解密主密钥来自新环境变量
`CONFIG_ENCRYPTION_KEY`（32 字节 hex，**必填**，同一套部署所有实例必须同值）。

授权方的 `authorizer_refresh_token` / `access_token` / `component_verify_ticket` 属运行时数据，进 DB/缓存。
完整清单与装载流程见 `.claude/rules/coding/config.md`。

## Primary Keys

**[重要]** 所有表主键统一由 **Redis idgen** 在 INSERT 前生成，`BIGINT NOT NULL`（**有符号，禁止 UNSIGNED**——
负数区间预留给系统预置/特殊语义记录），DDL **不**声明 `AUTO_INCREMENT`。
Repository 持有注入的 `*idgen.Generator`，用 `ids.Insert(ctx, "<table>", func(id int64) error { ... })` 取号并插入。
完整规则见 `.claude/rules/coding/database.md`。

## API Conventions

本服务有**四类端点，信封规则各不相同**，写 handler 前先认清自己在哪一类：

| 端点 | 信封 | 说明 |
|------|------|------|
| `/api/v1/...`、`/api/admin/v1/...` | **标准信封**，HTTP 恒 `200` | 成功 `{code:200,data}`／创建 `{code:201,data}`／无内容 `{code:200,data:null}`／错误 `{code,subCode,message,requestId}`。一律用 `httpx.OK/Created/NoData/ErrorL/ErrorS/Fail` |
| `/inner/...` | **`{code:0, msg, data}`** | **[重要] 下游契约，不可改**：下游业务服务按它解析，`code != 0` 即按失败处理。与标准信封的 `code:200` **刻意不同**，不要"顺手统一"。错误码固定小集合：1001 ticket 未就绪 / 1002 授权方需重新授权 / 1003 微信接口失败 / 1004 参数错误 / **1005 系统未初始化**。1005 由 `middleware.RequireInitialized` 就绪门统一短路；就绪检查失败但**不是**未初始化（读库失败、主密钥解不开密文）走 1003 并记 Error 日志。**当前无鉴权**，靠网络隔离，不对公网暴露 |
| `/ops/...` 运维接口 | **标准信封**，HTTP 恒 `200` | 供外部定时任务调用（如令牌审计流水清理）。鉴权头 `X-Ops-Token`，仅在环境变量 `OPS_TOKEN` 配了值时才注册；未配时整组路由不存在 |
| `/wx/...` 微信回调 | **无信封** | **三条出口，不再是「恒返 success」**（2026-08-17 起，见下） |

**[重要] `/wx` 的三条出口**（`callback.Pipeline.Process` 返回的 `Result` 决定，handler 不做判断）：

| 情形 | 给微信 |
|------|--------|
| 报文已解密、已识别、路由到了处理器，**处理器返回错误** | **空 body** → 微信 5 秒后重推（最多 3 次），且幂等允许重来 |
| 落库本身失败（DB 抖动） | **空 body**（什么都没存下来，重推是唯一补救） |
| 下游给了被动回复 | 加密后的 XML 回包（`Encrypt`/`MsgSignature`/`TimeStamp`/`Nonce`） |
| **其余一切** —— 缺 `msg_signature`、未初始化、验签/解密/解析失败、AppId 不符、幂等命中、无处理器、未配下推地址、下推已停用 | 明文 `success` |

最后一行的共同点是**重推多少次结果都一样**：回非 `success` 只换来 3 次白推、一条用户可见的
「该公众号提供的服务出现故障」，以及被刷爆的日志。设计与完整论证见
`docs/superpowers/specs/2026-08-17-authorizer-event-dispatch-design.md` §6。

- 500 一律 `httpx.Fail(c, status, msgKey, err)`（记录真实 err + request_id 后再写信封）；4xx 用 `ErrorL`。
- 中间件按 `RequestID → Recovery → AccessLog` 顺序在 `router.New` 注册。
- `/health` 探活豁免"恒 200"，返回真实 HTTP 状态码供探针判活。

## [重要] 微信凭据安全

`component_access_token`、`authorizer_access_token`、`authorizer_refresh_token`、`component_verify_ticket`、
`AppSecret`、`EncodingAESKey`：**不打日志**（必须打时只留前 4 位+长度）、**不进 git**、**不出现在错误信息里**。
回调必须**先验签再解密**；解出的 `AppId` 与本服务配置的服务商 appid 不一致时**直接忽略**（防串数据）。

**例外（已决策，不要"顺手修掉"）**：回调流水表 `callback_event` 的 `payload` 列**无条件落全量解密内容**，
含 ticket 等凭据——完整流水才能支撑审计与故障重放。凭据入库在本项目是刻意选择，
不要以安全为由改成脱敏或选择性落值。**目前没有内置的回调清理命令**，
留存期由部署方按 `received_at` 自行分批删除，写法见父工作区 `docs/deployment.md`「回调流水的留存」。

## 对外接口兼容

下游业务服务一旦接入，接口改动**默认必须**向后兼容：

- ✅ 加字段、加可选参数、加新接口、放宽校验 —— 老调用方忽略即可
- ✅ DDL 加列必带 `DEFAULT`，存量数据在同一 SQL 文件里 `UPDATE ... WHERE ...` 就地补齐
- ❌ 删字段、改字段语义、改返回结构、改路径、收紧请求校验；**尤其 `/inner/*` 的 `code:0` 契约**

## Detailed Rules (load on demand)

| Topic | File |
|-------|------|
| Go coding standards（命名 / 错误 / 日志 / context / 测试 / 格式） | `.claude/rules/coding/go.md` |
| 数据库与迁移脚本（纯 SQL / idgen 主键 / `sqls/`） | `.claude/rules/coding/database.md` |
| 环境变量清单与配置装载（新增/修改 env var 必看） | `.claude/rules/coding/config.md` |
| 微信服务商能力基线与实施阶段 | 父工作区 `docs/capability-inventory.md` |
| 各阶段设计文档 | 父工作区 `docs/superpowers/specs/` |
