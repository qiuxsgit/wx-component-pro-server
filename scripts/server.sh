#!/usr/bin/env bash
#
# server.sh — 目标机上的服务控制脚本：start / stop / restart / status。
#
# 由 CI 部署时 rsync 到 $APP_DIR/scripts/server.sh，随后 ssh 过来执行。
# start 会一直等到应用真的起来（/health 通）才返回；起不来就 tail 日志并退非零，
# 让流水线红掉而不是"部署成功但服务是死的"。
#
# 环境变量（都有缺省，通常不用设）：
#   APP_DIR        根目录            缺省：本脚本所在目录的上一级
#   BIN            server 二进制     缺省：$APP_DIR/bin/server
#   ENV_FILE       启动前 source 的 env 文件   缺省：$APP_DIR/.env
#   HOST_ENV_FILE  本机专属覆盖，在 ENV_FILE 之后 source   缺省：$APP_DIR/.env.host
#   LOGFILE        nohup 的 stdout+stderr     缺省：$APP_DIR/logs/server.log
#   PIDFILE        pid 文件          缺省：$APP_DIR/run/server.pid
#   HEALTH_PATH    健康检查路径      缺省：/health
#   START_TIMEOUT  等待健康的秒数    缺省：60
#   STOP_TIMEOUT   等待退出的秒数    缺省：30
#   POLL_INTERVAL  轮询间隔秒        缺省：1
#
#   LB_CONF_FILE   摘流量配置（手工放在本机，或随 deploy.sh 的 wxc_config_dir 下发）   缺省：$APP_DIR/.lb.conf
#
# 摘流量（发布时先把本机端口 NAT 到一个固定返回 502 的地址，让上游 Nginx 的被动健康检查
# 尽快把本机摘掉）是**可选**的：没有 $LB_CONF_FILE 就不摘。需要时在该文件里写：
#   LB_NAT=on
#   FIREWALL_SCRIPT=/path/to/firewall.sh   # 接受 nat|unat <port> <host> <port>
#   LB_BACKUP_HOST=10.0.0.90
#   LB_BACKUP_PORT=8090
#
# [注意] start 成功后会额外探一次初始化状态并提示（见 report_init_hint）。

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
APP_DIR="${APP_DIR:-$(cd "$SCRIPT_DIR/.." && pwd)}"

BIN="${BIN:-$APP_DIR/bin/server}"
ENV_FILE="${ENV_FILE:-$APP_DIR/.env}"
HOST_ENV_FILE="${HOST_ENV_FILE:-$APP_DIR/.env.host}"
LOGFILE="${LOGFILE:-$APP_DIR/logs/server.log}"
PIDFILE="${PIDFILE:-$APP_DIR/run/server.pid}"

HEALTH_PATH="${HEALTH_PATH:-/health}"
START_TIMEOUT="${START_TIMEOUT:-60}"
STOP_TIMEOUT="${STOP_TIMEOUT:-30}"
POLL_INTERVAL="${POLL_INTERVAL:-1}"

LB_CONF_FILE="${LB_CONF_FILE:-$APP_DIR/.lb.conf}"

# --- 发布摘流量：只认 $LB_CONF_FILE ------------------------------------------
# 每次调用先回到「不摘」的缺省，再读本机文件。load_env 之后会再调一次，
# 这样 .env 里残留的 LB_* 盖不掉它 ——「摘流量配置只有一个来源」才成立。
lb_config() {
  LB_NAT="off"
  FIREWALL_SCRIPT=""
  LB_BACKUP_HOST=""
  LB_BACKUP_PORT=""
  if [[ -f "$LB_CONF_FILE" ]]; then
    # shellcheck disable=SC1090
    source "$LB_CONF_FILE"
  fi
}
lb_config

log() { printf '%s %s\n' "[$(date '+%Y-%m-%d %H:%M:%S')]" "$*"; }
die() { log "ERROR: $*" >&2; exit 1; }

# 把 .env 导进环境。set -a 让 source 进来的变量自动 export，
# 这样 nohup 起的子进程才拿得到（Go 侧全部配置走环境变量）。
load_env() {
  if [[ -f "$ENV_FILE" ]]; then
    set -a
    # shellcheck disable=SC1090
    source "$ENV_FILE"
    set +a
  else
    log "WARN: env file not found at $ENV_FILE — 进程将只拿到当前 shell 的环境变量"
  fi

  # .env 由发布流程下发、多台共用同一份，每次部署都会覆盖；
  # 每台机自己才知道的值（GOMEMLIMIT 必须按本机内存现算）写在 .env.host，部署从不碰它。
  # 后 source 的覆盖先 source 的。它只对本脚本起的进程生效 —— admin-cli 的 config.Load 不读它，
  # 而 GOMEMLIMIT 这类 Go runtime 变量本来也只对 server 进程有意义。
  if [[ -f "$HOST_ENV_FILE" ]]; then
    set -a
    # shellcheck disable=SC1090
    source "$HOST_ENV_FILE"
    set +a
  fi

  # [重要] source .env 用的是 set -a，里面若残留 LB_*（早期版本曾把它们配在 .env）
  # 会盖掉 $LB_CONF_FILE 的值。这里重新盖回来，让「摘流量配置只有一个来源」
  # 这句话真的成立，而不是一句愿望。
  lb_config
}

app_port() { printf '%s' "${PORT:-8080}"; }
health_url() { printf 'http://127.0.0.1:%s%s' "$(app_port)" "$HEALTH_PATH"; }

running_pid() {
  [[ -f "$PIDFILE" ]] || return 1
  local pid
  pid="$(cat "$PIDFILE" 2>/dev/null || true)"
  [[ -n "$pid" ]] || return 1
  kill -0 "$pid" 2>/dev/null || return 1
  printf '%s' "$pid"
}

# 探一次健康。成功 = HTTP 2xx（curl -f）且响应体含 status:ok。
# [重要] /health 豁免本项目"HTTP 恒 200"的信封约定，它返回真实状态码供探针判活。
probe_health() {
  local body
  body="$(curl -fsS -m 5 "$(health_url)" 2>/dev/null)" || return 1
  printf '%s' "$body" | grep -q '"status":"ok"'
}

# [重要] /health 通 ≠ 服务可用。未初始化时它照样返 ok（它只探活，不看初始化状态）。
# 所以启动成功后再探一次初始化状态：没初始化就把话说明白，并告诉运维 token 在哪。
# 探测失败不影响启动判定 —— 这只是提示。
report_init_hint() {
  local status
  status="$(curl -fsS -m 5 "http://127.0.0.1:$(app_port)/api/admin/v1/setup/status" 2>/dev/null || true)"
  [[ -n "$status" ]] || return 0

  if printf '%s' "$status" | grep -q '"initialized":true'; then
    log "初始化状态：已初始化"
    return 0
  fi

  log "⚠️  服务已启动但**尚未初始化**：所有 /inner 会返 1005，微信回调会被丢弃（仍回 success，不会报错）。"
  log "    初始 token 取法（二选一）："
  log "      grep 'INITIAL SETUP TOKEN' ${LOG_FILE:-$LOGFILE}"
  log "      （若配了 LOG_FILE 但该路径不可写，应用日志会回退到 stdout，即 ${LOGFILE}；两个都找一下）"
  log "      cat ${SETUP_TOKEN_FILE:-$APP_DIR/data/initial-setup-token}"
  log "    然后走 POST /api/admin/v1/setup/unlock → /setup/complete。"
  log "    注意必须走 HTTPS —— 会话 Cookie 带 Secure，纯 HTTP 下浏览器与 curl 都不会回传。"
}

# 守的是 $LB_CONF_FILE 被改坏（把地址删空了但 LB_NAT=on）这种情况 ——
# 正常路径下不会触发。空着就是把入包 DNAT 进黑洞，不如当场停下。
lb_require_backup() {
  [[ -n "$LB_BACKUP_HOST" && -n "$LB_BACKUP_PORT" ]] || die \
    "LB_NAT=on 但 \$LB_CONF_FILE 里的 LB_BACKUP_HOST/LB_BACKUP_PORT 是空的。
     这两个值要指向那个**固定返回 502 的端口**，不是指向另一个能提供服务的实例。"
}

# 摘流量的原理：把本机端口 DNAT 到一个**固定返回 502 的端口**（不是备机，
# 那个地址上没有本服务）。nginx 收到 502 后由 http.inc 里的
# proxy_next_upstream http_502 接手，把请求转给下一个 upstream server。
#
# [重要] 因此它只有在 **nginx upstream 里有第二个 server** 时才真正消除中断。
# 只有一台时，nginx 无处可转，客户端照样拿到 502 —— 与不摘的区别仅是
# 「快速 502」而非「连接被拒」。当前 wx_component_pro 就是单 server 状态。
lb_offload() {
  [[ "$LB_NAT" == "on" ]] || { log "LB_NAT=off — 跳过摘流量"; return 0; }
  lb_require_backup
  [[ -x "$FIREWALL_SCRIPT" ]] || die "firewall script not found or not executable: $FIREWALL_SCRIPT"
  log "draining from LB: nat $(app_port) -> ${LB_BACKUP_HOST}:${LB_BACKUP_PORT}"
  "$FIREWALL_SCRIPT" nat "$(app_port)" "$LB_BACKUP_HOST" "$LB_BACKUP_PORT" \
    || die "LB offload (firewall nat) failed — aborting stop"
}

lb_restore() {
  [[ "$LB_NAT" == "on" ]] || { log "LB_NAT=off — 跳过回流"; return 0; }
  lb_require_backup
  [[ -x "$FIREWALL_SCRIPT" ]] || die "firewall script not found or not executable: $FIREWALL_SCRIPT"
  log "restoring LB traffic: unat $(app_port) -> ${LB_BACKUP_HOST}:${LB_BACKUP_PORT}"
  "$FIREWALL_SCRIPT" unat "$(app_port)" "$LB_BACKUP_HOST" "$LB_BACKUP_PORT" \
    || die "LB restore (firewall unat) failed — instance is healthy but still drained"
}

# 启动失败时**刻意不自动回流**：这台已经坏了，把流量收回来只会让请求打在一个
# 关着的端口上（502），不如继续由备机接着。但它必须被喊出来 ——
# 否则这台会静默地永久待在轮转之外，下次谁也想不起来。
warn_still_drained() {
  [[ "$LB_NAT" == "on" ]] || return 0
  log "⚠️  本机仍处于**摘流状态**（$(app_port) → ${LB_BACKUP_HOST}:${LB_BACKUP_PORT}）。" >&2
  log "    修好后重跑 start 会自动回流；若要手工回流：" >&2
  log "    $FIREWALL_SCRIPT unat $(app_port) $LB_BACKUP_HOST $LB_BACKUP_PORT" >&2
}

# --- commands ----------------------------------------------------------------
cmd_start() {
  if pid="$(running_pid)"; then
    log "already running (pid $pid)"
    load_env
    probe_health || die "running process failed health check; refusing to restore LB traffic"
    lb_restore
    report_init_hint
    return 0
  fi

  [[ -x "$BIN" ]] || die "binary not found or not executable: $BIN"

  load_env
  mkdir -p "$(dirname "$LOGFILE")" "$(dirname "$PIDFILE")"

  # 轮转上一轮日志，让每次启动写一个干净的文件。
  # 拼 $$（调用方 pid）避免同一秒内多次重启撞名把旧备份覆盖掉。
  if [[ -f "$LOGFILE" ]]; then
    local log_dir backup_dir ts backup_path
    log_dir="$(dirname "$LOGFILE")"
    backup_dir="$log_dir/backup"
    mkdir -p "$backup_dir"
    ts="$(date '+%y%m%d_%H%M%S')_$$"
    backup_path="$backup_dir/server_${ts}.log"
    mv "$LOGFILE" "$backup_path"
    log "rotated previous log to $backup_path"
  fi

  log "starting $BIN"
  nohup "$BIN" >>"$LOGFILE" 2>&1 &
  local pid=$!
  echo "$pid" >"$PIDFILE"
  log "launched (pid $pid), waiting for health at $(health_url)"

  local waited=0
  while (( waited < START_TIMEOUT )); do
    # 进程在启动过程中死掉就立刻失败，不要干等到超时。
    # 常见死因：CONFIG_ENCRYPTION_KEY 缺失或格式不对、DB/Redis 连不上、
    # 已初始化但主密钥变了导致解不开 system_config。
    if ! kill -0 "$pid" 2>/dev/null; then
      rm -f "$PIDFILE"
      log "process exited during startup — last log lines:" >&2
      tail -n 30 "$LOGFILE" >&2 || true
      if [[ -n "${LOG_FILE:-}" && "$LOG_FILE" != "$LOGFILE" ]]; then
        log "    （应用日志单独写 LOG_FILE=${LOG_FILE}，若不可写会回退到上面这份；两边都看一下）" >&2
        tail -n 30 "$LOG_FILE" >&2 2>/dev/null || true
      fi
      warn_still_drained
      die "server failed to start"
    fi
    if probe_health; then
      log "started (pid $pid) — healthy after ${waited}s"
      lb_restore
      report_init_hint
      return 0
    fi
    sleep "$POLL_INTERVAL"
    waited=$(( waited + POLL_INTERVAL ))
  done

  log "health check timed out after ${START_TIMEOUT}s — terminating (pid $pid)" >&2
  tail -n 30 "$LOGFILE" >&2 || true
  if [[ -n "${LOG_FILE:-}" && "$LOG_FILE" != "$LOGFILE" ]]; then
    log "    （应用日志单独写 LOG_FILE=${LOG_FILE}，若不可写会回退到上面这份；两边都看一下）" >&2
    tail -n 30 "$LOG_FILE" >&2 2>/dev/null || true
  fi
  kill -TERM "$pid" 2>/dev/null || true
  warn_still_drained
  die "server did not become healthy in time"
}

cmd_stop() {
  # 先摘流量再动进程 —— 需要 PORT，所以要先 load_env。
  load_env
  lb_offload

  local pid
  if ! pid="$(running_pid)"; then
    log "not running"
    rm -f "$PIDFILE"
    return 0
  fi

  log "stopping (pid $pid) with SIGTERM"
  kill -TERM "$pid" 2>/dev/null || true

  local waited=0
  while (( waited < STOP_TIMEOUT )); do
    if ! kill -0 "$pid" 2>/dev/null; then
      rm -f "$PIDFILE"
      log "stopped (pid $pid gone after ${waited}s)"
      return 0
    fi
    sleep "$POLL_INTERVAL"
    waited=$(( waited + POLL_INTERVAL ))
  done

  log "still alive after ${STOP_TIMEOUT}s — sending SIGKILL (pid $pid)" >&2
  kill -KILL "$pid" 2>/dev/null || true
  while kill -0 "$pid" 2>/dev/null; do
    sleep "$POLL_INTERVAL"
  done
  rm -f "$PIDFILE"
  log "stopped (pid $pid killed)"
}

cmd_restart() {
  cmd_stop
  cmd_start
}

cmd_status() {
  local pid
  if pid="$(running_pid)"; then
    load_env
    if probe_health; then
      log "running (pid $pid) — healthy"
      report_init_hint
    else
      log "running (pid $pid) — NOT healthy"
      return 1
    fi
  else
    log "stopped"
    return 3
  fi
}

main() {
  local action="${1:-}"
  case "$action" in
    start)   cmd_start   ;;
    stop)    cmd_stop    ;;
    restart) cmd_restart ;;
    status)  cmd_status  ;;
    *)
      echo "Usage: $0 {start|stop|restart|status}" >&2
      exit 2
      ;;
  esac
}

main "$@"
