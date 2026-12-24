# wx-component-pro-server

Server for a WeChat Open Platform third-party platform (服务商 / component). Written in Go. Supports a single third-party platform only.

[中文](README.md) | English

This repository is a submodule of [wx-component-pro](https://gitee.com/qiuxsgit/wx-component-pro-workspace). See the workspace README for the overall introduction and the one-command demo. Detailed docs are in Chinese.

## Scope

The server supports one provider and multiple customer workspaces. It serves the admin console, WeChat Workbench and public website.

- Receives `component_verify_ticket`; issues and renews the component token and authorizer tokens ahead of expiry.
- Authorization flow: pre-auth code, authorization page URL, authorization callback, and the authorized / updateauthorized / unauthorized events.
- The provider verifies, decrypts, deduplicates and records callbacks. The Official Account service matches automatic replies. The provider forwards events and encrypts replies for WeChat.
- Mini Program development on behalf of authorizers: code template library, uploading trial versions, submitting for review, releasing, rolling back, server domains, privacy settings.
- Workspace management includes customer sign-in, permissions, account ownership, access keys, project resources and credits.
- The [Official Account service](https://gitee.com/qiuxsgit/wx-component-pro-oa-server) manages articles, menus, automatic replies and operational data. The provider validates sessions, supplies tokens and exchanges WeChat OAuth codes.

Downstream applications manage end users, referrals, rebates and business sessions. `code2session` returns only `openid`, `unionid` and `session_key`.

The per-feature list is in [`FEATURES.md`](FEATURES.md). The full capability inventory and phases are in the workspace's [`docs/capability-inventory.md`](https://gitee.com/qiuxsgit/wx-component-pro-workspace/blob/master/docs/capability-inventory.md).

## Tech stack

| Item | Choice |
|------|--------|
| Language | Go 1.25.7 |
| HTTP | Gin |
| Database | MySQL 8.0, `database/sql` + `go-sql-driver/mysql`, plain SQL, no ORM |
| Cache | Redis (`go-redis/v9`). Primary key counters, token cache and distributed locks live in Redis |
| Logging | `log/slog`, JSON format; in-app rotation with lumberjack when writing to a file |
| Shared Go library | [wx-component-pro-common](https://gitee.com/qiuxsgit/wx-component-pro-common) provides request signing, AES-256-GCM credential encryption and ID generation |

## Layout

```
wx-component-pro-server/
├── cmd/
│   ├── server/main.go        entry point: wires config / DB / cache / router, graceful shutdown
│   └── admin-cli/main.go     ops CLI; every one-off script is a subcommand here
├── internal/
│   ├── bootstrap/            runtime wiring and provider services
│   ├── userapi/              /api/v1 workspaces, access keys and Official Account integration
│   ├── oaclient/             event delivery to the Official Account service
│   ├── project/              projects and resources
│   ├── mcp/                  platform MCP
│   ├── projectmcp/           workspace project MCP
│   ├── innerapi/             /inner intranet API
│   ├── adminapi/             /api/admin/v1 admin console API
│   ├── opsapi/               /ops ops API
│   ├── callback/             /wx callback pipeline: verify, decrypt, dedupe, persist, route
│   ├── dispatch/             authorizer event dispatch
│   ├── cache/                Cache interface + local / redis implementations + distributed lock
│   ├── config/               environment loading, DSN, slog setup
│   ├── database/             MySQL connection pool
│   ├── httpx/                response helpers (standard envelope + inner envelope)
│   ├── middleware/           RequestID / Recovery / AccessLog / readiness gate
│   └── router/               route registration
├── pkg/                      reusable libraries: wxopen (WeChat client) · wxcrypto (callback crypto)
├── sqls/
│   ├── full/v<version>.sql   complete schema of that version, for new installs
│   ├── release/v<version>.sql  delta from the previous version, for upgrades; frozen
│   └── develop/develop.sql   DDL added since the last archive
├── scripts/                  server.sh (start/stop) · deploy.sh + deploy-lib.sh (build and deploy)
├── Dockerfile
└── .env.example              configuration template
```

Key packages under [internal/](internal/) include the following.

| Domain | Directories |
| --- | --- |
| Customer accounts, sessions and permissions | `account/`, `usersession/`, `tenant/`, `tenantperm/` |
| Administrators, setup and configuration | `adminuser/`, `adminsession/`, `setup/`, `systemconfig/`, `platformsetting/` |
| Tickets, authorizers, authorization, tokens and reconciliation | `component/`, `authorizer/`, `authflow/`, `token/`, `tokenaudit/`, `reconcile/` |
| Mini Program registration, development and releases | `mpregistration/`, `mpdev/`, `mpversion/` |
| AI editing, credits and usage | `oaedit/`, `aicredit/` |

Dependencies always flow handler → service → repository. No layer skipping, no reverse imports. DB, cache, config and logger are injected through constructors; there is no global state.

## Endpoint groups

Routes are registered in `internal/router/router.go`. Each group has its own response envelope and authentication:

| Group | Caller | Envelope | Authentication |
|-------|--------|----------|----------------|
| `GET /health` | probes | `{"status":"ok"}` with a real HTTP status code | none |
| `POST /wx/isv/callback`, `POST /wx/isv/app/:appid/callback` | WeChat | no envelope; three outcomes, see below | none; messages are verified with `msg_signature` |
| `/inner/*` | downstream services | `{"code":0,"msg":"","data":...}`; any non-zero `code` is a failure; error codes 1001–1005 | **none**. Protected only by network isolation and must not be reachable from the internet. Returns `1005` before setup |
| `/api/admin/v1/*` | admin console | HTTP is always 200. Success `{"code":200,"data":...}`, failure `{"code":4xx/5xx,"message":...,"requestId":...}` | `setup/*` and `auth/login` need no session; everything else needs the admin session cookie and returns `403` before setup |
| `/api/public/v1/site` | Website and Workbench | Standard envelope | Public branding and site configuration |
| `/api/v1/tenants/*` | WeChat Workbench | Standard envelope for regular JSON endpoints | Workspace session, membership and permissions |
| `/api/v1/integration/authorizer-access-token` | Downstream services | Standard envelope | Workspace access key signature |
| `/api/v1/internal/oa/*` | Official Account service | Service API | Signed requests over the private network only |
| `/mcp`, `/api/v1/mcp` | Platform and project MCP clients | Streamable HTTP / JSON-RPC | Platform and personal bearer tokens respectively |
| `/ops/*` | scheduled jobs | same as admin | `X-Ops-Token` header. The whole group is not registered when `OPS_TOKEN` is empty |

The `code:0` envelope of `/inner` is a fixed contract with downstream services. It differs from the admin `code:200` envelope on purpose; do not unify them. Endpoints, parameters and error codes are documented in the workspace's [`docs/integration.md`](https://gitee.com/qiuxsgit/wx-component-pro-workspace/blob/master/docs/integration.md). The full admin endpoint table is in [`docs/code-map/server.md`](https://gitee.com/qiuxsgit/wx-component-pro-workspace/blob/master/docs/code-map/server.md).

The reply to WeChat on `/wx` is decided by the result of `callback.Pipeline.Process`:

| Case | Reply |
|------|-------|
| Decrypted, recognized, routed to a handler, and **the handler returned an error** | **Empty body**. WeChat retries after 5 seconds, up to 3 times; idempotency allows the retry |
| Persisting the event failed (database hiccup) | **Empty body**. Nothing was stored; a retry is the only way to recover |
| The downstream service returned a passive reply | Encrypted XML (`Encrypt` / `MsgSignature` / `TimeStamp` / `Nonce`) |
| Everything else: missing `msg_signature`, not set up, signature / decryption / parsing failure, AppId mismatch, duplicate, no handler, no dispatch URL configured, dispatch disabled | Plain-text `success` |

The last row covers cases where a retry gives the same result. Replying anything but `success` there only causes 3 useless retries and a user-visible "this account's service is unavailable" message.

## Local development

You need Go 1.25.7, Docker and `openssl`. Run the commands below from the root of this repository.

1. Start MySQL 8.0 and Redis in Docker, bound to localhost only:

   ```bash
   docker run -d --name wxcp-dev-mysql -p 127.0.0.1:3306:3306 \
     -e MYSQL_ROOT_PASSWORD=wxcp-dev -e MYSQL_DATABASE=wxcp \
     mysql:8.0 --character-set-server=utf8mb4 --collation-server=utf8mb4_unicode_ci
   docker run -d --name wxcp-dev-redis -p 127.0.0.1:6379:6379 \
     redis:7-alpine redis-server --appendonly yes
   ```

   The workspace `docker-compose.yml` does not publish the MySQL and Redis ports to the host, so `go run` on the host cannot reach them. That is why two separate containers are used here.

2. Create the tables: run the highest version in `sqls/full/`, then `develop.sql`. MySQL needs 10 to 20 seconds after start before it accepts connections.

   ```bash
   docker exec -i wxcp-dev-mysql mysql -uroot -pwxcp-dev wxcp < "$(ls sqls/full/*.sql | sort -V | tail -n 1)"
   docker exec -i wxcp-dev-mysql mysql -uroot -pwxcp-dev wxcp < sqls/develop/develop.sql
   ```

3. Copy the config and fill in the master key and database password. `LOG_FILE` and `SETUP_TOKEN_FILE` in `.env.example` are production paths; change them for local use:

   ```bash
   cp .env.example .env
   sed -i.bak \
     -e "s/^CONFIG_ENCRYPTION_KEY=.*/CONFIG_ENCRYPTION_KEY=$(openssl rand -hex 32)/" \
     -e "s/^DB_PASSWORD=.*/DB_PASSWORD=wxcp-dev/" \
     -e "s|^LOG_FILE=.*|LOG_FILE=|" \
     -e "s|^SETUP_TOKEN_FILE=.*|SETUP_TOKEN_FILE=/tmp/wxcp-initial-setup-token|" \
     .env && rm .env.bak
   ```

   With `LOG_FILE` empty, logs go to stdout. `.env` is ignored by git; never commit it.

4. Initialize platform settings after creating the tables, then start the server.

   ```bash
   go run ./cmd/admin-cli migrate-platform-settings
   go run ./cmd/server
   ```

   It listens on `:8080` and starts in the not-set-up state: `curl -s http://127.0.0.1:8080/inner/component-access-token` returns `1005`, the log contains an `INITIAL SETUP TOKEN` line, and the same token is written to `/tmp/wxcp-initial-setup-token`.

5. Setup is done through the admin console's `/setup` wizard. In another terminal, run `npm run dev` in `wx-component-pro-admin` (it proxies `/api` to `127.0.0.1:8080`) and open <http://localhost:5173/setup> in Chrome or Firefox. Locally WeChat cannot push to you, so no ticket arrives and the token endpoints keep returning `1001` after setup.

When done, `docker rm -f -v wxcp-dev-mysql wxcp-dev-redis` removes both containers and their data.

## Configuration

Environment variables configure the process. Administrators maintain platform settings in the admin console. The server and `admin-cli` look for `.env` themselves: first `ENV_FILE`, then the parent of the executable's directory, then the current directory. Variables already set in the environment win.

| Variable | Notes |
|----------|-------|
| `CONFIG_ENCRYPTION_KEY` | **Required**. Master key that encrypts the platform credentials in the database; generate with `openssl rand -hex 32`. Same value on every instance. If lost, the ciphertext can never be decrypted |
| `DB_HOST` `DB_PORT` `DB_USER` `DB_PASSWORD` `DB_NAME` | **Required**. MySQL connection; database name defaults to `wxcp` |
| `MC_TYPE` `REDIS_ADDR` `REDIS_PASSWORD` `REDIS_DB` | Cache. The code default is `local` (in-process); the template sets `redis`. Production must use `redis`, even with one instance: with `local` the primary key counters reset on restart |
| `PORT` | Listen port, default `8080` |
| `LOG_FILE` | Empty means stdout; in production use an absolute path, rotated in-app |
| `SETUP_TOKEN_FILE` | Where the initial setup token is written; absolute path in production; deleted after setup |
| `OA_SERVICE_URL`, `OA_INBOUND_ACCESS_KEY`, `OA_INBOUND_ACCESS_SECRET` | Official Account service address and paired service credentials. See [deployment](https://gitee.com/qiuxsgit/wx-component-pro-workspace/blob/develop/docs/oa-deployment.md). |
| `OPS_TOKEN` | Key for `/ops`. When empty, the `/ops` group is not registered |
| `DISPATCH_TIMEOUT_MS` | Overall timeout for event dispatch, default `3500`, range 1–5000 |
| `GOMEMLIMIT` | Read by the Go runtime. Compute per production host from its memory and put it in `$APP_DIR/.env.host` |

The platform AppID, AppSecret, Token and EncodingAESKey are **not** environment variables. They are entered in the `/setup` wizard after the first start and stored encrypted in the `system_config` table.

The full list and value ranges are in [`.env.example`](.env.example) and [`.claude/rules/coding/config.md`](.claude/rules/coding/config.md). Production notes are in section 3 of the workspace [`docs/deployment.md`](https://gitee.com/qiuxsgit/wx-component-pro-workspace/blob/master/docs/deployment.md).

## Database

`sqls/develop/develop.sql` holds DDL added since the last archive. Archiving generates both the delta at `release/v<version>.sql` and the complete schema at `full/v<version>.sql`. For a fresh install, run the latest `full/` script. A tagged release applies its own delta before deployment. When skipping versions, apply the missing historical deltas in order first.

Commands and common mistakes are in section 2 of [`docs/deployment.md`](https://gitee.com/qiuxsgit/wx-component-pro-workspace/blob/master/docs/deployment.md). Rules for writing DDL (primary keys allocated from Redis, no `AUTO_INCREMENT`, no foreign keys, new columns must have a `DEFAULT`) are in [`.claude/rules/coding/database.md`](.claude/rules/coding/database.md).

## `admin-cli`

The ops command-line tool reads the same `.env` as the server.

```bash
go run ./cmd/admin-cli sync-authorizers        # local
bin/admin-cli sync-authorizers                 # in the deploy directory
```

`sync-authorizers [--dry-run]` fetches every authorized appid from WeChat and compares the list with the local database. It is read-only. `--dry-run` is reserved for the future and changes nothing today. The three kinds of findings and what to do about them are in section 8.1 of [`docs/deployment.md`](https://gitee.com/qiuxsgit/wx-component-pro-workspace/blob/master/docs/deployment.md).

`migrate-platform-settings` initializes or migrates platform quotas and operational settings. Use `import-official-ai` to import legacy AI environment settings.

`execute-sql --file PATH [--count]` runs release SQL statement by statement using the database settings. `--count` parses the file and prints the statement count without connecting.

Other ops tasks are not in `admin-cli`:

- Token audit records are pruned with `POST /ops/token-audit/prune?days=<days to keep>`. It needs `OPS_TOKEN` and the `X-Ops-Token` request header.
- The callback log table `callback_event` has no built-in prune command yet. Delete old rows in batches according to your retention period; see section 8.3 of `docs/deployment.md`.

New ops scripts go into `cmd/admin-cli` as subcommands. Do not add separate binaries.

## Build and deploy

**Binaries.** The output is static, so the target host does not need a matching glibc:

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o bin/server ./cmd/server
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o bin/admin-cli ./cmd/admin-cli
```

The deploy directory (`$APP_DIR` below) contains `bin/`, `scripts/server.sh`, `.env` (mode 0600), `.env.host`, `logs/`, `run/` and `data/`. Two scripts:

- `scripts/server.sh start|stop|restart|status` runs on the target host. `start` loads `.env` and `.env.host`, starts the process in the background and polls `/health` for up to 60 seconds. `status` returns 0 when healthy, 1 when running but unhealthy, 3 when not running. It does not restart the process after a crash.
- `scripts/deploy.sh` runs on a build machine: it builds both binaries, then drains and stops each instance before rsync. It starts the instance and restores traffic after a successful health check. A failure stops the rollout. Required: `wxc_server_host` (comma-separated ssh targets) and `wxc_deploy_path` (absolute deploy directory on the targets). Optional: `wxc_env_file` (ship a `.env`) or `wxc_config_dir` (ship a whole config directory that must contain `.env`; other files on the target are left alone), `wxc_config_version`, `ONLY_ADMIN=1` (deploy `admin-cli` only). It refuses to overwrite a target's `.env` whose master key differs from the new one.

Set `wxc_tag=vX.Y.Z-YYYYMMDD` to the checked-out annotated tag. If it includes `sqls/release/vX.Y.Z.sql`, deployment first runs that script on the first target host. SQL errors stop deployment. `ONLY_ADMIN=1` deploys the CLI and skips SQL.

```bash
wxc_server_host=root@web1,root@web2 \
wxc_deploy_path=/web/deploy/wx-component-pro-server \
bash scripts/deploy.sh
```

**Container**:

```bash
docker build -t wx-component-pro-server .
docker run -d --name wxcp-server \
  --env-file /secure/wxcp-server.env \
  -v wxcp-server-data:/app/data \
  -p 127.0.0.1:8080:8080 \
  wx-component-pro-server
```

The image's `ENTRYPOINT` is `/app/bin/server`; `/app/bin/admin-cli` sits next to it (`docker exec wxcp-server /app/bin/admin-cli sync-authorizers`). The image runs as a non-root user, logs to stdout (`LOG_FILE` empty), defaults `MC_TYPE` to `redis`, writes the initial setup token to `/app/data/initial-setup-token`, and declares `/app/data` as a volume. `--build-arg VERSION=<version>` writes a version string into the binary.

The directory layout, `.lb.conf` traffic draining, Nginx configuration and first-run setup for both routes are in [`docs/deployment.md`](https://gitee.com/qiuxsgit/wx-component-pro-workspace/blob/master/docs/deployment.md).

## Tests and quality gate

Unit tests need no database and never call WeChat (WeChat calls sit behind interfaces and tests use fakes):

```bash
go test ./...
```

Integration tests use the `integration` build tag and currently cover the repository SQL in `internal/callback` and `internal/dispatch`. Point `WXC_TEST_DSN` at a test database; without it the packages are skipped:

```bash
WXC_TEST_DSN='user:pass@tcp(127.0.0.1:3306)/wxcp_test?parseTime=true&charset=utf8mb4&loc=Local' \
  go test -tags integration ./internal/callback/ ./internal/dispatch/
```

Create the tables in the test database first, as in the Database section (latest `full/` plus `develop.sql`). **Never point it at production**: the tests delete rows with their own key prefixes.

Before committing, all three checks must pass, plus the unit tests:

```bash
gofmt -l .            # must print nothing
go vet ./...
golangci-lint run
go test ./...
```

`golangci-lint` does not check gofmt formatting, so run `gofmt -l .` separately. Coding rules are in [`.claude/rules/coding/go.md`](.claude/rules/coding/go.md); the contribution process is in [`CONTRIBUTING.md`](CONTRIBUTING.md).

## License

[AGPL-3.0-only](LICENSE)
