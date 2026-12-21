# wx-component-pro-server

微信开放平台第三方平台（服务商）的服务端，Go 实现，只支持单服务商模式。

中文 | [English](README.en.md)

本仓库是 [wx-component-pro](https://gitee.com/qiuxsgit/wx-component-pro-workspace) 的子模块，整体介绍与一键体验见工作区 README。

## 简介与边界

本服务支撑一个微信第三方平台和多个客户工作空间，为平台管理端、微信工作台和官网提供接口。

- 接收 `component_verify_ticket`，签发并提前续期服务商令牌与授权方令牌。
- 授权链路：预授权码、授权页链接、授权回调，以及授权、更新授权、取消授权三类事件。
- 回调接收与分发。服务商负责验签、解密、幂等和流水，公众号服务匹配自动回复，服务商负责下游转发和回复加密。
- 代小程序开发：代码模板库、上传体验版、提审、发布、回退、服务器域名、隐私协议。
- 工作空间管理。提供客户登录、成员权限、微信账号归属、访问密钥、项目资料库和点数管理。
- 公众号协作。向[公众号服务](https://gitee.com/qiuxsgit/wx-component-pro-oa-server)提供会话核验、授权令牌和网页授权换码。图文、菜单、自动回复及运营数据由公众号服务管理。

授权方的终端用户、业务邀请、返利和业务会话由下游管理。`code2session` 只返回 `openid`、`unionid` 和 `session_key`。

逐项能力清单见 [`FEATURES.md`](FEATURES.md)，能力全集与实施阶段见工作区的 [`docs/capability-inventory.md`](https://gitee.com/qiuxsgit/wx-component-pro-workspace/blob/master/docs/capability-inventory.md)。

## 技术栈

| 项 | 选型 |
|----|------|
| 语言 | Go 1.25.7 |
| HTTP | Gin |
| 数据库 | MySQL 8.0，`database/sql` + `go-sql-driver/mysql`，纯 SQL，无 ORM |
| 缓存 | Redis（`go-redis/v9`）。主键计数器、令牌缓存、分布式锁都在 Redis |
| 日志 | `log/slog`，JSON 格式；写文件时用 lumberjack 在应用内轮转 |
| 公共 Go 库 | [wx-component-pro-common](https://gitee.com/qiuxsgit/wx-component-pro-common) 提供访问密钥签名、AES-256-GCM 凭据加密与主键取号 |

## 目录结构

```
wx-component-pro-server/
├── cmd/
│   ├── server/main.go        入口：装配 config / DB / cache / router，优雅关闭
│   └── admin-cli/main.go     运维 CLI，所有一次性脚本都作为它的子命令
├── internal/
│   ├── bootstrap/            运行时装配和服务商能力
│   ├── userapi/              /api/v1 工作台、访问密钥和公众号服务接口
│   ├── oaclient/             向公众号服务发送事件与消息
│   ├── project/              项目和资料库
│   ├── mcp/                  平台 MCP
│   ├── projectmcp/           工作台项目 MCP
│   ├── innerapi/             /inner 内网接口
│   ├── adminapi/             /api/admin/v1 管理端接口
│   ├── opsapi/               /ops 运维接口
│   ├── callback/             /wx 回调管线：验签、解密、幂等、落库、路由
│   ├── dispatch/             授权方事件下推
│   ├── cache/                Cache 接口 + local / redis 实现 + 分布式锁
│   ├── config/               环境变量装载、DSN 组装、slog 初始化
│   ├── database/             MySQL 连接池
│   ├── httpx/                响应助手（标准信封 + inner 信封）
│   ├── middleware/           RequestID / Recovery / AccessLog / 就绪门
│   └── router/               路由注册
├── pkg/                      可复用库：wxopen（微信客户端）· wxcrypto（回调加解密）
├── sqls/
│   ├── full/v<版本>.sql      该版本的完整 schema，新装用
│   ├── release/v<版本>.sql   该版本相对上一版的增量，升级用，已冻结
│   └── develop/develop.sql   上次归档之后新增的 DDL
├── scripts/                  server.sh（启停）· deploy.sh + deploy-lib.sh（构建并部署）
├── Dockerfile
└── .env.example              配置模板
```

主要业务包位于 [internal/](internal/)。

| 业务 | 目录 |
| --- | --- |
| 客户账号、会话与成员权限 | `account/`、`usersession/`、`tenant/`、`tenantperm/` |
| 平台管理员、初始化与配置 | `adminuser/`、`adminsession/`、`setup/`、`systemconfig/`、`platformsetting/` |
| 票据、授权方、授权流程、令牌和对账 | `component/`、`authorizer/`、`authflow/`、`token/`、`tokenaudit/`、`reconcile/` |
| 小程序注册、开发和发布 | `mpregistration/`、`mpdev/`、`mpversion/` |
| AI 编辑、点数和用量 | `oaedit/`、`aicredit/` |

依赖方向固定为 handler → service → repository，不跳层、不反向 import。DB、cache、config、logger 都通过构造器注入，没有全局状态。

## 接口分组

路由在 `internal/router/router.go` 注册。各组的响应信封与鉴权方式不同：

| 分组 | 调用方 | 信封 | 鉴权 |
|------|--------|------|------|
| `GET /health` | 探针 | `{"status":"ok"}`，返回真实 HTTP 状态码 | 无 |
| `POST /wx/isv/callback`、`POST /wx/isv/app/:appid/callback` | 微信 | 无信封，三条出口见下表 | 无。报文用 `msg_signature` 验签 |
| `/inner/*` | 下游业务服务 | `{"code":0,"msg":"","data":...}`，`code` 非 0 即失败，错误码 1001–1005 | **无**，只靠网络隔离，不能对公网暴露。未初始化时统一返回 `1005` |
| `/api/admin/v1/*` | 管理端 | HTTP 恒 200。成功 `{"code":200,"data":...}`，失败 `{"code":4xx/5xx,"message":...,"requestId":...}` | `setup/*` 与 `auth/login` 不要求会话；其余要求管理员会话 Cookie，未初始化时返回 `403` |
| `/api/public/v1/site` | 官网与工作台 | 标准信封 | 公开品牌和站点配置 |
| `/api/v1/tenants/*` | 微信工作台 | 普通 JSON 接口使用标准信封 | 工作台会话、工作空间和成员权限 |
| `/api/v1/integration/authorizer-access-token` | 下游服务 | 标准信封 | 工作空间访问密钥签名 |
| `/api/v1/internal/oa/*` | 公众号服务 | 服务间接口 | 内网签名调用，禁止公网访问 |
| `/mcp`、`/api/v1/mcp` | 平台与项目 MCP 客户端 | Streamable HTTP / JSON-RPC | 分别校验平台和个人 Bearer 令牌 |
| `POST /callback/toapis` | ToAPIs 图片任务回执 | Webhook 响应 | HMAC 签名 |
| `/ops/*` | 定时任务 | 同管理端 | `X-Ops-Token` 请求头。`OPS_TOKEN` 未配置时整组不注册 |

`/inner` 的 `code:0` 信封是对下游的固定契约，与管理端的 `code:200` 刻意不同，不要统一。接口清单、参数与错误码含义见工作区的 [`docs/integration.md`](https://gitee.com/qiuxsgit/wx-component-pro-workspace/blob/master/docs/integration.md)，管理端接口全表见 [`docs/code-map/server.md`](https://gitee.com/qiuxsgit/wx-component-pro-workspace/blob/master/docs/code-map/server.md)。

`/wx` 给微信的回复由 `callback.Pipeline.Process` 的结果决定：

| 情形 | 给微信 |
|------|--------|
| 报文已解密、已识别、路由到了处理器，**处理器返回错误** | **空 body**。微信 5 秒后重推，最多 3 次，幂等允许重来 |
| 落库本身失败（DB 抖动） | **空 body**。什么都没存下来，重推是唯一补救 |
| 下游给了被动回复 | 加密后的 XML 回包（`Encrypt` / `MsgSignature` / `TimeStamp` / `Nonce`） |
| 其余情形：缺 `msg_signature`、未初始化、验签/解密/解析失败、AppId 不符、幂等命中、无处理器、未配下推地址、下推已停用 | 明文 `success` |

最后一行的共同点是重推多少次结果都一样，回非 `success` 只会换来 3 次白推和一条用户可见的「该公众号提供的服务出现故障」。

## 本地开发

需要 Go 1.25.7、Docker 和 `openssl`。以下命令在本仓库根目录执行。

1. 用 Docker 起一个 MySQL 8.0 和一个 Redis，端口只绑在本机：

   ```bash
   docker run -d --name wxcp-dev-mysql -p 127.0.0.1:3306:3306 \
     -e MYSQL_ROOT_PASSWORD=wxcp-dev -e MYSQL_DATABASE=wxcp \
     mysql:8.0 --character-set-server=utf8mb4 --collation-server=utf8mb4_unicode_ci
   docker run -d --name wxcp-dev-redis -p 127.0.0.1:6379:6379 \
     redis:7-alpine redis-server --appendonly yes
   ```

   工作区根目录的 `docker-compose.yml` 没有把 MySQL 和 Redis 的端口映射到宿主机，所以本机 `go run` 连不上它们，这里单独起两个容器。

2. 建表：执行 `sqls/full/` 里版本号最大的一份，再执行 `develop.sql`。MySQL 刚启动时要等十几秒才能连上。

   ```bash
   docker exec -i wxcp-dev-mysql mysql -uroot -pwxcp-dev wxcp < "$(ls sqls/full/*.sql | sort -V | tail -n 1)"
   docker exec -i wxcp-dev-mysql mysql -uroot -pwxcp-dev wxcp < sqls/develop/develop.sql
   ```

3. 复制配置，填主密钥与数据库密码。`.env.example` 里的 `LOG_FILE` 与 `SETUP_TOKEN_FILE` 是生产路径，本地改掉：

   ```bash
   cp .env.example .env
   sed -i.bak \
     -e "s/^CONFIG_ENCRYPTION_KEY=.*/CONFIG_ENCRYPTION_KEY=$(openssl rand -hex 32)/" \
     -e "s/^DB_PASSWORD=.*/DB_PASSWORD=wxcp-dev/" \
     -e "s|^LOG_FILE=.*|LOG_FILE=|" \
     -e "s|^SETUP_TOKEN_FILE=.*|SETUP_TOKEN_FILE=/tmp/wxcp-initial-setup-token|" \
     .env && rm .env.bak
   ```

   `LOG_FILE` 留空时日志写 stdout。`.env` 已被 git 忽略，不要提交。

4. 建表后初始化平台设置，再启动服务。

   ```bash
   go run ./cmd/admin-cli migrate-platform-settings
   go run ./cmd/server
   ```

   服务监听 `:8080`。此时处于未初始化状态：`curl -s http://127.0.0.1:8080/inner/component-access-token` 返回 `1005`，日志里有一行 `INITIAL SETUP TOKEN`，同一个 token 也写在 `/tmp/wxcp-initial-setup-token`。

5. 初始化要用管理端的 `/setup` 向导。另开终端启动 `wx-component-pro-admin` 的 `npm run dev`（`/api` 会代理到 `127.0.0.1:8080`），用 Chrome 或 Firefox 打开 <http://localhost:5173/setup>。本地收不到微信推送，ticket 不会到，取令牌接口初始化后会一直返回 `1001`。

用完后 `docker rm -f -v wxcp-dev-mysql wxcp-dev-redis` 删除这两个容器和它们的数据。

## 配置速查

公众号 AI 编辑在管理端「AI 管理」配置提供商和四个预设角色的 Agent。模型来自提供商目录，凭据在服务端加密存储。计费开启时在「AI 模型定价」为相应提供商和模型设置用量上限及有效价格。正文改动由工作台编辑者保存到微信。

升级旧实例时，从执行增量 SQL 前到新服务端和管理端切换完成，暂停修改 AI 配置。先执行发布增量 SQL。有数据库模型绑定的实例会自动迁移。仅用 `OFFICIAL_AI_ENDPOINT`、`OFFICIAL_AI_MODEL` 和 `OFFICIAL_AI_API_KEY` 配置旧实例的，在 SQL 成功后、切换流量前使用同一部署配置运行 `admin-cli import-official-ai`。命令可重跑，已停用或删除的 Agent 不会被重建。内网网关仍需保留 `OFFICIAL_AI_ENDPOINT` 以复用部署信任配置。旧根地址和 `/v1` 作为 API 基础地址拼接模型目录与对话路径。旧完整调用路径继续用于对话，模型目录按提供商的基础地址读取。

进程启动配置来自环境变量，平台业务配置由管理端维护。服务端与 `admin-cli` 启动时会自己找 `.env`：先看 `ENV_FILE`，再看可执行文件上一级目录，最后看当前目录。已经存在的环境变量优先。

| 变量 | 说明 |
|------|------|
| `CONFIG_ENCRYPTION_KEY` | **必填**。加密库中服务商凭据的主密钥，`openssl rand -hex 32` 生成。所有实例同值，丢失则密文永久不可解 |
| `DB_HOST` `DB_PORT` `DB_USER` `DB_PASSWORD` `DB_NAME` | **必填**。MySQL 连接，库名默认 `wxcp` |
| `MC_TYPE` `REDIS_ADDR` `REDIS_PASSWORD` `REDIS_DB` | 缓存。代码默认 `local`（进程内），模板里是 `redis`。生产必须 `redis`，单实例也一样：`local` 重启后主键计数器归零 |
| `PORT` | 监听端口，默认 `8080` |
| `LOG_FILE` | 留空写 stdout；生产填绝对路径，应用内轮转 |
| `SETUP_TOKEN_FILE` | 初始 token 落盘路径，生产填绝对路径，初始化完成后自动删除 |
| `OA_SERVICE_URL`、`OA_INBOUND_ACCESS_KEY`、`OA_INBOUND_ACCESS_SECRET` | 公众号服务地址和成对配置的服务间凭据，见[公众号部署](https://gitee.com/qiuxsgit/wx-component-pro-workspace/blob/develop/docs/oa-deployment.md) |
| `OPS_TOKEN` | `/ops` 的密钥。留空则 `/ops` 整组不注册 |
| `DISPATCH_TIMEOUT_MS` | 事件下推的整体超时，默认 `3500`，取值 1–5000 |
| `GOMEMLIMIT` | Go 运行时读取，生产每台按内存现算，写在 `$APP_DIR/.env.host` |

服务商的 AppID、AppSecret、Token、EncodingAESKey **不走环境变量**，首次启动后在 `/setup` 向导里填写，加密存进 `system_config` 表。

完整清单与取值范围见 [`.env.example`](.env.example) 与 [`.claude/rules/coding/config.md`](.claude/rules/coding/config.md)，生产相关的说明见工作区 [`docs/deployment.md`](https://gitee.com/qiuxsgit/wx-component-pro-workspace/blob/master/docs/deployment.md) 第 3 节。

## 数据库

`sqls/develop/develop.sql` 记录上次归档后的 DDL。归档时生成 `release/v<版本>.sql` 增量和 `full/v<版本>.sql` 完整 schema。新装使用最新的 `full/`。按 tag 发布时，部署脚本在部署前执行本版增量。跨版本升级时，先按版本顺序补齐历史增量。

具体命令与常见错误见 [`docs/deployment.md`](https://gitee.com/qiuxsgit/wx-component-pro-workspace/blob/master/docs/deployment.md) 第 2 节。写 DDL 的规则（主键由 Redis 取号、禁 `AUTO_INCREMENT` 与外键、加列必须带 `DEFAULT`）见 [`.claude/rules/coding/database.md`](.claude/rules/coding/database.md)。

## `admin-cli`

运维命令行工具，与服务端读同一份 `.env`。

```bash
go run ./cmd/admin-cli sync-authorizers        # 本地
bin/admin-cli sync-authorizers                 # 部署目录下
```

`sync-authorizers [--dry-run]` 拉取微信侧全部已授权的 appid，与本地库对账，只读不写库。`--dry-run` 为将来预留，目前不改变行为。输出的三类结论及处理方法见 [`docs/deployment.md`](https://gitee.com/qiuxsgit/wx-component-pro-workspace/blob/master/docs/deployment.md) 第 8.1 节。

`execute-sql --file PATH [--count]` 逐条执行发布 SQL，只需要数据库配置。`--count` 只解析并输出语句数。

`migrate-platform-settings` 初始化或迁移平台额度和运营配置。升级旧版 AI 环境变量配置时使用 `import-official-ai`。

其它运维操作不在 `admin-cli` 里：

- 令牌审计流水的清理走 `POST /ops/token-audit/prune?days=<保留天数>`，需要配置 `OPS_TOKEN`，请求带 `X-Ops-Token` 头。
- 回调流水表 `callback_event` 目前没有内置的清理命令，按自己的留存期分批删除，写法见 `docs/deployment.md` 第 8.3 节。

新增运维脚本时，作为 `cmd/admin-cli` 的子命令加进去，不要新建独立的二进制。

## 构建与部署

**二进制**。产物是静态二进制，目标机不需要匹配的 glibc：

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o bin/server ./cmd/server
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o bin/admin-cli ./cmd/admin-cli
```

部署目录（下文 `$APP_DIR`）的布局是 `bin/`、`scripts/server.sh`、`.env`（权限 0600）、`.env.host`、`logs/`、`run/`、`data/`。两个脚本：

- `scripts/server.sh start|stop|restart|status`：在目标机上启停。`start` 加载 `.env` 与 `.env.host` 后后台启动，轮询 `/health` 最多 60 秒；`status` 健康返回 0，不健康返回 1，未运行返回 3。它不负责崩溃后自动拉起。
- `scripts/deploy.sh`：在构建机上运行，构建两个二进制，再逐台 ssh 到目标机同步并重启。必填 `wxc_server_host`（逗号分隔的 ssh 目标）与 `wxc_deploy_path`（目标机上的部署目录绝对路径）；可选 `wxc_env_file`（下发一份 `.env`）或 `wxc_config_dir`（下发整个配置目录，须含 `.env`，不删目标机上的其它文件）、`wxc_config_version`、`ONLY_ADMIN=1`（只部署 `admin-cli`）。下发的 `.env` 与目标机现有主密钥不同时拒绝覆盖。

传入当前检出的注解 tag `wxc_tag=vX.Y.Z-YYYYMMDD` 时，部署前会在首台目标机执行 `sqls/release/vX.Y.Z.sql`（文件存在时）。SQL 失败会中止部署。`ONLY_ADMIN=1` 只部署 CLI，跳过 SQL。

```bash
wxc_server_host=root@web1,root@web2 \
wxc_deploy_path=/web/deploy/wx-component-pro-server \
bash scripts/deploy.sh
```

**容器**：

```bash
docker build -t wx-component-pro-server .
docker run -d --name wxcp-server \
  --env-file /secure/wxcp-server.env \
  -v wxcp-server-data:/app/data \
  -p 127.0.0.1:8080:8080 \
  wx-component-pro-server
```

镜像的 `ENTRYPOINT` 是 `/app/bin/server`，同目录还有 `/app/bin/admin-cli`（`docker exec wxcp-server /app/bin/admin-cli sync-authorizers`）。镜像以非 root 用户运行，日志写 stdout（`LOG_FILE` 为空），`MC_TYPE` 默认 `redis`，初始 token 写在 `/app/data/initial-setup-token`，`/app/data` 是数据卷。可以用 `--build-arg VERSION=<版本>` 把版本号写进二进制。

两种方式的目录布局、`.lb.conf` 摘流量、Nginx 配置、首次初始化步骤都在 [`docs/deployment.md`](https://gitee.com/qiuxsgit/wx-component-pro-workspace/blob/master/docs/deployment.md)。

## 测试与质量门控

单元测试不连数据库，也不会请求微信服务器（微信调用都收在接口后面，测试用 fake）：

```bash
go test ./...
```

集成测试带 `integration` 构建标签，目前覆盖 `internal/callback` 与 `internal/dispatch` 的仓储 SQL。用环境变量 `WXC_TEST_DSN` 指定测试库，没设置时整包跳过：

```bash
WXC_TEST_DSN='user:pass@tcp(127.0.0.1:3306)/wxcp_test?parseTime=true&charset=utf8mb4&loc=Local' \
  go test -tags integration ./internal/callback/ ./internal/dispatch/
```

测试库要先按「数据库」一节建好表（最新的 `full/` 加 `develop.sql`）。**不要指向生产库**，用例会删除自己前缀的测试数据。

提交前三项检查必须全部通过，另跑一遍单元测试：

```bash
gofmt -l .            # 必须没有输出
go vet ./...
golangci-lint run
go test ./...
```

`golangci-lint` 不检查 gofmt 格式，所以 `gofmt -l .` 要单独跑。编码规范见 [`.claude/rules/coding/go.md`](.claude/rules/coding/go.md)，贡献流程见 [`CONTRIBUTING.md`](CONTRIBUTING.md)。

## 许可证

[AGPL-3.0-only](LICENSE)
