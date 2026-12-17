# 配置规范

全部配置走**环境变量**。无硬编码密钥或端口。本地用 `.env`（gitignored），永不提交；
新增变量同步补进 `.env.example`（**只写变量名与安全的示例值，绝不写真实密钥**）。

## 环境变量清单

| 变量 | 默认 | 说明 |
|------|------|------|
| `PROJECT_MCP_ORIGIN` | (空) | 个人项目 MCP 的工作台外部来源，含协议和端口 |
| `PORT` | `8080` | HTTP 监听端口 |
| `DB_HOST` | `127.0.0.1` | MySQL 主机 |
| `DB_PORT` | `3306` | MySQL 端口 |
| `DB_USER` | `root` | MySQL 用户 |
| `DB_PASSWORD` | (空) | MySQL 密码 |
| `DB_NAME` | `wxcp` | MySQL 数据库（必填） |
| `LOG_LEVEL` | `info` | `debug` / `info` / `warn` / `error` |
| `LOG_FILE` | (空) | 空=日志写 stdout（本地）；非空=写该文件并启用应用内轮转。**生产必须填绝对路径**（如 `/opt/wx-component-pro/logs/app.log`）——启动脚本在 `nohup` 前不做 `cd`，相对路径会按「执行脚本时所在目录」解析而非 `$APP_DIR`。不可写时向 stderr 打醒目告警并回退 stdout，**不会**静默无日志。不用系统 logrotate：`nohup >>` 下需 `copytruncate`（有丢日志窗口）且配置落在仓库外 |
| `LOG_MAX_SIZE_MB` | `100` | 单个日志文件上限，超过即轮转（仅 `LOG_FILE` 非空时生效） |
| `LOG_MAX_BACKUPS` | `14` | 保留的历史日志文件数上限。与 `LOG_MAX_AGE_DAYS` 是**且**关系（先按数量筛，剩下的再按天数筛，取交集），实际回溯窗口取两者中更严的那个 |
| `LOG_MAX_AGE_DAYS` | `30` | 历史日志文件最长保留天数，与上条取交集生效 |
| `LOG_COMPRESS` | `true` | 历史日志文件是否 gzip |
| `MC_TYPE` | `local` | 缓存后端：`local`（进程内）或 `redis`。**多实例部署必须 `redis`**（idgen 取号 + component_access_token 共享） |
| `REDIS_ADDR` | `127.0.0.1:6379` | Redis 地址（仅 `MC_TYPE=redis`） |
| `REDIS_PASSWORD` | (空) | Redis 密码，可空 |
| `REDIS_DB` | `0` | Redis 库索引 |
| `IDGEN_OFFSET` / `IDGEN_STEP` | `1` / `1` | 主键 ID 公式 `id = offset + (raw-1)*step`，预留多 Redis 取号 |
| `IDGEN_HEAL` | `false` | 主键冲突自愈开关，详见 `coding/database.md` |
| `CONFIG_ENCRYPTION_KEY` | (无，**必填**) | `system_config` 三项密钥的 AES-256-GCM 主密钥，hex 编码 64 字符（`openssl rand -hex 32`）。**同一套部署的所有实例必须同值**，也是 `server` 与 `admin-cli` **两个二进制**共同的硬启动依赖。**丢失则库中密文永久不可解**，恢复流程见下方「凭据填错或主密钥丢失的恢复」 |
| `ENV_FILE` | (空) | 显式指定 `.env` 路径。留空则按「可执行文件上一级 → 当前目录」自动找（见下方「装载流程」）。**它本身当然不能写在 `.env` 里**——那是先有鸡还是先有蛋 |
| `DISPATCH_TIMEOUT_MS` | `3500` | 单次**授权方事件下推**的整体超时（毫秒，含连接与读体）。上限受微信的 5 秒约束，调大要同步缩减其它环节预算；**取值须在 1..5000，越界启动失败**。不做本地重试——重推就是重试 |
| `TOKEN_AUDIT_ENABLED` | `true` | 令牌申请审计总开关。`false` 时装 `tokenaudit.Nop`，四个采集点照常跑但不留痕 |
| `TOKEN_AUDIT_QUEUE_SIZE` | `4096` | 审计内存队列容量，**须在 256..65536，越界启动失败**。满了即丢弃并在 flush 时 WARN 累计条数——审计绝不阻塞令牌接口 |
| `TOKEN_AUDIT_BATCH_SIZE` | `200` | 攒够多少条立刻落一批，**须在 1..1000 且不得大于 QUEUE_SIZE**（大于就永远攒不满一批） |
| `TOKEN_AUDIT_FLUSH_MS` | `1000` | 攒不够批时的兜底落库间隔（毫秒），**须在 100..10000** |
| `OPS_TOKEN` | (空) | `/ops` 组的 `X-Ops-Token` 期望值，供外部定时任务调 `POST /ops/token-audit/prune`。**留空即整组不注册**（不是「不鉴权」）。该组随管理端暴露在公网，安全性全压在它身上：`openssl rand -hex 32` 生成，并在 Nginx 再加限速与来源 IP 允许列表 |
| `SETUP_TOKEN_FILE` | `./data/initial-setup-token` | 初始 token 落盘路径，权限 `0600`，初始化完成后删除。**生产必须填绝对路径**，与 `LOG_FILE` 同坑：启动脚本在 `nohup` 前不做 `cd`，相对路径按「执行脚本时所在目录」解析而非 `$APP_DIR` |

## 租户登录与授权回跳

| 变量 | 默认 | 说明 |
|------|------|------|
| `USER_AUTH_REDIRECT_HOSTS` | (空) | 租户授权回跳允许的主机名，多个主机用逗号分隔。留空时无法生成租户授权链接 |
| `MCP_PUBLIC_ORIGIN` | (空) | Agent MCP 反代对外的完整 HTTP(S) 来源，含必要端口，不带路径。配置后 `/mcp` 仅接受该 Host，并用其校验浏览器 Origin；公网使用 HTTPS。 |
| `USER_AUTH_PUBLIC_ORIGINS` | (空) | 官网登录态查询允许的 HTTP(S) 来源，多个用逗号分隔。每项包含协议、主机和必要的端口，不带路径 |
| `CAPTCHA_PROVIDER` | `image` | 租户 API 人机验证，当前支持图形验证码 |

租户 API 使用 Secure Cookie，反代 `/api/v1/` 时走 HTTPS。沿用管理端的来源 IP 约定，最外层反代覆盖
`X-Forwarded-For`，后端端口仅对可信代理开放，验证码和短信的 IP 限频据此区分客户端。

## 微信开放平台第三方平台凭据

**[重要] 这四项不走环境变量**（2026-08-15 起）。首次启动时服务进入未初始化状态，
访问 `/setup` 用日志里的一次性初始 token 解锁后填写，其中三项密钥以 AES-256-GCM
加密存进 `system_config` 表，主密钥来自 `CONFIG_ENCRYPTION_KEY`。

| 项 | 存储 |
|----|------|
| `component_appid` | `system_config` 明文列（非秘密，对账日志要用） |
| `app_secret` / `token` / `encoding_aes_key` | `system_config` 密文列 |

**边界**：只有解密主密钥进环境变量；服务商凭据与授权方运行时凭据
（`authorizer_refresh_token`、`authorizer_access_token`、`component_verify_ticket`）
统一进 DB／缓存。

**[重要] 老的 `COMPONENT_*` 四个环境变量已删除**，留在 `.env` 里也**不会**被读取，
更不会报错——存量部署原地升级时忘了走 `/setup`，表现是服务正常起来但所有 `/inner` 返 1005。

### 凭据填错或主密钥丢失的恢复

向导阶段的 `Validate` 只证明 `wxcrypto.New` 能构造（EncodingAESKey 43 位且可 base64 解码）。
**AppID / AppSecret 在向导阶段无法校验**——校验需要 `component_access_token`，
而它需要 ticket，最长 10 分钟后才到。等发现填错，`/setup/*` 已经 404，且本轮没有改凭据的端点。

恢复步骤（缺一不可）：

1. `DELETE FROM system_config;` —— `admin_user` **保留**，管理员账号不必重建
2. **重启每一个实例**。`bootstrap.Registry.cur` 是进程内的 `atomic.Pointer`，
   一旦装配就永不清空：没重启的实例会继续用旧凭据跑，且它的 `/setup` 仍是 404。
   **这一步最容易漏，漏了会表现为「改完还是老样子」**
3. 新的初始 token 出现在**抢到 `SetNX` 的那台**的日志里（`grep 'INITIAL SETUP TOKEN'`）
   或它的 `SETUP_TOKEN_FILE`
4. 重走向导。**用同一个用户名**，密码会被覆盖；用别的用户名会多出一个删不掉的账号

主密钥（`CONFIG_ENCRYPTION_KEY`）丢失走同一条路：密文不可解，只能清表重填。
注意主密钥配错时服务是**启动失败**而不是降级成未初始化——
日志为 `setup.Prepare 装配已初始化的系统失败（主密钥是否变更？）`，
这时该做的是把主密钥改回来，**不是**清表重走向导。

## Go 运行时环境变量（不经 `config.Load`）

下表由 **Go runtime 自己**读取，不是 `Config` 字段——新增时**不要**往 `Config` 结构体加字段。
启动脚本用 `set -a; source .env; source .env.host; set +a` 导出后再 `nohup "$BIN"`，所以写在这两个文件里就能生效，无需改 Go 代码。
**生产上 `.env` 由发布流程下发、多台共用**（见下方「生产配置下发（可选）」），每台机专属的值一律写 `.env.host`。

**[重要] 这几个只吃 `server.sh` 那条路径，`Load()` 的 `.env` 自动加载对它们无效**：
Go runtime 在 `main` 之前就把 `GOMEMLIMIT` / `GOGC` 读完了，那时 `config.Load` 还没跑。
直接 `./bin/admin-cli` 跑时它们不生效 —— CLI 是短命进程，本来也不需要。

| 变量 | 默认 | 说明 |
|------|------|------|
| `GOMEMLIMIT` | (空=无上限) | Go 堆软上限。**生产每台必配且取值不同**；本地开发留空 |
| `GOGC` | `100` | 保持默认。**不要**设 `off`——`GOGC=off` + `GOMEMLIMIT` 会让 RSS 常驻上限附近，把同机其它服务的余量吃干 |
| `GOMAXPROCS` | (自动) | 刻意不配：生产是 VM 而非容器 CPU quota，Go 自动读到的核数是对的 |

### [重要] `GOMEMLIMIT` 生产必配

生产机**无 swap**。Go 默认 `GOGC=100` 会让堆长到存活量 2 倍才回收，尖峰时进程不是「变慢」
而是被 OOM killer 杀掉；而 nginx 开源版只有被动健康检查，实例死后流量仍会打过来直到
`fail_timeout` 窗口攒够失败次数。配了 `GOMEMLIMIT`，堆逼近上限时 Go 转激进 GC——宁可慢，不被杀。

定值步骤（**在目标机上算，禁止跨机照抄**——各机规格未必对称）：

1. `free -k` 看总量与余量
2. `ps -o rss=,cmd= -p "$(cat run/server.pid)"` 看本进程当前 RSS
3. 进程预算 = 总内存 − OS 预留(~150M) − 同机其它进程
4. `GOMEMLIMIT ≈ 进程预算 × 0.9`（留 10%：该值只覆盖 Go runtime 管理的内存，不含二进制 text/data 段、OS 碎片、cgo 分配）

算例（示意）：总 1G 的机器、同机另跑一个实例 → OS 150M + 另一实例 200M，本进程预算 ~470M → `420MiB`。
**各机真实取值只写在该机自己的 `$APP_DIR/.env.host`**（部署从不碰它），不写进 `.env.example`、本文件或任何入库文档——机器 IP / 主机名 / 内存规格属于部署环境信息，不进代码仓库。

**软限制的代价**：若存活堆真的超过上限，Go 不会 OOM 而是持续 GC（GC 死亡螺旋），表现为延迟飙升而非进程消失。
所以它是保命阀不是容量方案——延迟异常时先查是不是撞了这个上限。

## 生产配置下发（可选）

`scripts/deploy.sh` / `scripts/deploy-lib.sh` 支持可选地下发一份准备好的 `.env`（或整个配置目录）到目标机，机制如下：

- `wxc_env_file`：指向一份准备好的 `.env` 文件（由调用方——CI 或人工——准备）。给了就在重启前由
  `scripts/deploy-lib.sh` 的 `sync_env_file` rsync 到每台的 `.env`（权限 `0600`）；不给则沿用目标机现有 `.env`
- `wxc_config_dir`：指向一个配置目录（如配置中心某版本下载下来的多个文件），与 `wxc_env_file` **二选一**，两个都给构建前即失败。
  `sync_config_dir` 把目录顶层文件逐个 rsync 到每台的 `$APP_DIR/`（权限 `0600`），**不带 `--delete`**：
  目标机上目录里没有的文件原样保留。可选的摘流量配置 `.lb.conf` 也可以这样随配置下发（各台拿到同一份）。
  构建前由 `check_config_dir` 校验，失败时报出文件名（不回显内容）：
  - 只收顶层**普通文件**，子目录与符号链接一律拒绝；文件名须匹配 `^[A-Za-z0-9._-]+$`
  - 拒绝部署自己管的名字：`bin` `scripts` `logs` `run` `data` `.env.host`（每台专属，部署从不碰）及 `.deployed-*`
  - **必须含 `.env`**，非空且有 `CONFIG_ENCRYPTION_KEY`；下面的主密钥守卫对目录里的 `.env` 同样生效
- `wxc_config_version`：该配置的版本标识（任意字符串，如 `v3`），下发成功后写进目标机
  `$APP_DIR/.deployed-config-version`，仅用于记录，不影响行为
- **[重要] 主密钥守卫**：目标机已有 `CONFIG_ENCRYPTION_KEY` 且与新配置不同 → **拒绝覆盖、不重启**，
  防止一次误改主密钥就让所有实例一起起不来。只比对 sha256，值不进日志。确属有意更换：删掉目标机 `.env`，
  或设 `wxc_allow_key_change=1`
- `ONLY_ADMIN=1` 时不下发也不替换配置：只构建部署 `admin-cli`，不重启 `server`，避免磁盘与进程内的配置对不上
- 手工跑 `scripts/deploy.sh` 不给 `wxc_env_file` / `wxc_config_dir` 时沿用目标机现有 `.env`

## 装载流程

- `internal/config.Load()` 一次性读取所有环境变量，返回不可变 `Config`
- `cmd/server/main.go` 与 `cmd/admin-cli/main.go` 共用同一 `Load()`，保证两个二进制的配置语义完全一致
- **`Load()` 会自己加载 `.env`**（`internal/config/dotenv.go`，2026-08-16 起）。查找顺序：
  `ENV_FILE` 指定的路径 → **可执行文件所在目录的上一级**（部署布局 `$APP_DIR/bin/<binary>` +
  `$APP_DIR/.env`，所以在哪个目录敲命令都一样）→ 当前工作目录（本地 `go run` 走这条）。
  - **已存在的环境变量优先**，文件只补缺失项。容器/systemd 注入的值不会被文件里的陈旧值盖掉，
    `FOO=1 ./bin/admin-cli ...` 这种临时覆盖也照常有效
  - **找不到文件不报错**（环境变量可以完全来自 shell）；**文件存在但有坏行则报错退出**——
    静默跳过会让「密码那行写错了」表现成连不上库
  - 报错**只带文件名与行号，绝不回显行内容**：`.env` 里就是 DB 密码与主密钥
  - 取值规则与 bash `source` 对齐（`export` 前缀、单/双引号、空格后的 `#` 是注释）——
    同一个文件 `scripts/server.sh` 也在 source，两边理解不一致就会出现
    「脚本起的服务好好的、CLI 却连不上库」这种查不动的问题
  - `server.sh` 的 `load_env()` 保留：它自己要用 `$PORT` 拼健康检查地址。
    两条路径叠加是幂等的（环境已齐时 `loadDotEnv` 就是空操作）
- `Config` 通过构造器注入到各域 service / repository，**禁止**包级全局或 `os.Getenv` 散落调用
- 新增配置项：在 `Config` 结构体加字段 → 在 `Load()` 加读取与默认值 → 同步更新本表与 `.env.example`
- **服务商凭据不经 `Load()`**：由 `internal/bootstrap` 在启动或首次请求时从 `system_config` 读取并解密，填进 `config.ComponentConfig` 后注入各服务。
