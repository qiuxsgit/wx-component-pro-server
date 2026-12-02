#!/usr/bin/env bash
#
# deploy-lib.sh — deploy.sh 与 Jenkinsfile 的「SQL 变更检测」阶段共用的函数库。
#
# 只能被 source，不能直接执行。调用方必须导出：
#   REPO_ROOT        仓库根目录（go.mod 所在处）
#   SCRIPT_DIR       本 scripts/ 目录
#   wxc_server_host  ssh 目标，逗号分隔；如 "root@web1" 或 "root@a,root@b"
#   wxc_deploy_path  每台机上的部署目录绝对路径
# 可选：
#   wxc_version      覆盖语义版本号；缺省走 `git describe --tags --always --dirty`，再缺省 "dev"
#   BUILD_NUMBER     Jenkins 构建号；缺省 "0"
#   GOOS / GOARCH    交叉编译目标；缺省 linux/amd64
#   SSH_OPTS         附加 ssh 参数；缺省 "-o BatchMode=yes"
#   ONLY_ADMIN       "1" 则只构建部署 admin-cli，跳过 server 二进制、控制脚本与重启
#   wxc_env_file     要下发到目标机 $wxc_deploy_path/.env 的配置文件（流水线从 配置中心 拉取）；
#                    不给则沿用目标机现有 .env。ONLY_ADMIN=1 时不下发
#   wxc_config_version  该配置在 配置中心 的已发布版本号（如 v3），写进目标机 .deployed-config-version
#   wxc_allow_key_change  "1" 才允许新配置的 CONFIG_ENCRYPTION_KEY 与目标机现有值不同

# Source-guard：直接执行没意义。
if [[ "${BASH_SOURCE[0]}" == "${0}" ]]; then
  echo "deploy-lib.sh is a library; source it from deploy.sh." >&2
  exit 2
fi

set -euo pipefail

GOOS="${GOOS:-linux}"
GOARCH="${GOARCH:-amd64}"
SSH_OPTS="${SSH_OPTS:--o BatchMode=yes}"

BIN_OUT="$REPO_ROOT/bin/server"
ADMIN_BIN_OUT="$REPO_ROOT/bin/admin-cli"
CONTROL_SCRIPT="$SCRIPT_DIR/server.sh"

VERSION_PKG="gitee.com/qiuxsgit/wx-component-pro-server/internal/version"

# 部署成功后写在目标机上，记录这台跑的是哪个 commit。
# 现在没有程序读它，纯粹给人排查用 —— 二进制里的版本号是 git describe
# （形如 v0.0.10-3-gabc1234），这个文件是唯一记着完整 SHA 的地方。
DEPLOYED_REV_FILE=".deployed-rev"
# 同理，记录这台的 .env 来自 配置中心 的哪个已发布版本（如 v3）。只有配置真的由流水线下发时才写。
DEPLOYED_CONFIG_FILE=".deployed-config-version"

log() { printf '%s %s\n' "[$(date '+%Y-%m-%d %H:%M:%S')]" "$*"; }
die() { log "ERROR: $*" >&2; exit 1; }

# --- 版本戳 -------------------------------------------------------------------
stamp_version() {
  VERSION="${wxc_version:-}"
  if [[ -z "$VERSION" ]]; then
    VERSION="$( cd "$REPO_ROOT" && git describe --tags --always --dirty 2>/dev/null || echo dev )"
  fi
  BUILD_NUM="${BUILD_NUMBER:-0}"
  BUILD_TIME="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  log "stamping version=$VERSION buildNum=$BUILD_NUM buildTime=$BUILD_TIME"

  SERVER_LDFLAGS="-s -w \
 -X ${VERSION_PKG}.Version=${VERSION} \
 -X ${VERSION_PKG}.BuildNum=${BUILD_NUM} \
 -X ${VERSION_PKG}.BuildTime=${BUILD_TIME}"
  export VERSION BUILD_NUM BUILD_TIME SERVER_LDFLAGS
}

# --- 构建 ---------------------------------------------------------------------
# CGO_ENABLED=0：产出静态二进制，目标机不需要匹配的 glibc，也不依赖 tzdata
# （version 包用固定时区偏移就是为了这个）。
build_server() {
  log "building ${GOOS}/${GOARCH} server -> $BIN_OUT"
  ( cd "$REPO_ROOT" && CGO_ENABLED=0 GOOS="$GOOS" GOARCH="$GOARCH" \
      go build -trimpath -ldflags="$SERVER_LDFLAGS" -o "$BIN_OUT" ./cmd/server )
  [[ -x "$BIN_OUT" ]] || die "build did not produce an executable at $BIN_OUT"
}

build_admin() {
  log "building ${GOOS}/${GOARCH} admin-cli -> $ADMIN_BIN_OUT"
  ( cd "$REPO_ROOT" && CGO_ENABLED=0 GOOS="$GOOS" GOARCH="$GOARCH" \
      go build -trimpath -ldflags='-s -w' -o "$ADMIN_BIN_OUT" ./cmd/admin-cli )
  [[ -x "$ADMIN_BIN_OUT" ]] || die "build did not produce an executable at $ADMIN_BIN_OUT"
}

# --- 目标机解析 ---------------------------------------------------------------
parse_hosts() {
  : "${wxc_server_host:?wxc_server_host is not set — export it in the Jenkins job}"
  : "${wxc_deploy_path:?wxc_deploy_path is not set — export it in the Jenkins job}"

  local raw host
  IFS=',' read -r -a __HOSTS <<< "$wxc_server_host"
  TARGETS=()
  for raw in "${__HOSTS[@]}"; do
    host="$(printf '%s' "$raw" | xargs)"
    [[ -n "$host" ]] && TARGETS+=("$host")
  done
  [[ ${#TARGETS[@]} -gt 0 ]] || die "no usable host parsed from wxc_server_host='$wxc_server_host'"
  log "deploying to ${#TARGETS[@]} host(s): ${TARGETS[*]}"
}

# --- 配置文件（来自 配置中心）-------------------------------------------------------
#
# 流水线把 配置中心 拉下来的 .env 路径放进 wxc_env_file；手工跑本脚本不给它时沿用目标机现有 .env。

sha256_hex() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum | cut -d' ' -f1; else shasum -a 256 | cut -d' ' -f1; fi
}

env_key_value() { sed -n 's/^CONFIG_ENCRYPTION_KEY=//p' "$1" | tail -n 1; }

# 构建之前就查：一份缺主密钥的配置要等 go build 跑完才报出来没有意义。
check_env_file() {
  [[ -n "${wxc_env_file:-}" ]] || return 0
  [[ -f "$wxc_env_file" && -s "$wxc_env_file" ]] || die "wxc_env_file 不存在或为空：$wxc_env_file"
  [[ -n "$(env_key_value "$wxc_env_file")" ]] || die "wxc_env_file 里没有 CONFIG_ENCRYPTION_KEY —— server 与 admin-cli 都起不来"
  log "config: ${wxc_env_file}（配置中心 ${wxc_config_version:-未知版本}）"
}

# [重要] 先比对主密钥再覆盖。CONFIG_ENCRYPTION_KEY 一旦与库里密文对不上，
# 新进程启动即失败（setup.Prepare 解不开 system_config），而旧进程已被 stop 掉 ——
# 在 配置中心 里误改一次主密钥就是两台一起停服。所以目标机已有主密钥且与新配置不同时**拒绝覆盖**。
# 只比 sha256，两边的值都不出现在日志里。
# 确属有意更换（例如尚未走 /setup 就发现填错）：先删目标机上的 .env，或设 wxc_allow_key_change=1。
sync_env_file() {
  local host="$1" local_digest remote_digest
  local_digest="$(env_key_value "$wxc_env_file" | tr -d '\n' | sha256_hex)"

  # shellcheck disable=SC2086
  remote_digest="$(ssh $SSH_OPTS "$host" "bash -s" <<REMOTE
set -euo pipefail
f='$wxc_deploy_path/.env'
k=\$( [ -f "\$f" ] && sed -n 's/^CONFIG_ENCRYPTION_KEY=//p' "\$f" | tail -n 1 || true )
if [ -z "\$k" ]; then echo absent; else printf '%s' "\$k" | sha256sum | cut -d' ' -f1; fi
REMOTE
)" || return $?

  if [[ "$remote_digest" != "absent" && "$remote_digest" != "$local_digest" ]]; then
    if [[ "${wxc_allow_key_change:-0}" != "1" ]]; then
      log "ERROR: [$host] 配置中心 配置里的 CONFIG_ENCRYPTION_KEY 与目标机现有的不同，拒绝覆盖 .env（服务未重启）" >&2
      log "ERROR: [$host] 确属有意更换：删掉 $wxc_deploy_path/.env 后重跑，或设 wxc_allow_key_change=1" >&2
      return 1
    fi
    log "[$host] WARN: 主密钥变更（wxc_allow_key_change=1），已初始化的库将无法解密 system_config"
  fi

  log "[$host] syncing .env from 配置中心 ${wxc_config_version:-}"
  # rsync 先写临时文件再 rename，server.sh 不会读到写了一半的 .env。
  # shellcheck disable=SC2086
  rsync -az --chmod=F600 -e "ssh $SSH_OPTS" \
    "$wxc_env_file" "$host:$wxc_deploy_path/.env" || return $?
}

# --- 单台部署 -----------------------------------------------------------------
# errexit 在被外层 if 屏蔽时不生效，故每步显式 `|| return $?` 传播失败，
# 避免被后续步骤的 0 退出码盖住。
deploy_to_host() {
  local host="$1"
  local only_admin="${ONLY_ADMIN:-0}"

  log "[$host] ensuring remote dirs exist under $wxc_deploy_path"
  # shellcheck disable=SC2086
  ssh $SSH_OPTS "$host" \
    "mkdir -p '$wxc_deploy_path/bin' '$wxc_deploy_path/scripts' '$wxc_deploy_path/logs' '$wxc_deploy_path/run' '$wxc_deploy_path/data'" || return $?

  if [[ "$only_admin" != "1" ]]; then
    log "[$host] syncing server binary"
    # shellcheck disable=SC2086
    rsync -avz --chmod=F755 -e "ssh $SSH_OPTS" \
      "$BIN_OUT" "$host:$wxc_deploy_path/bin/server" || return $?
  else
    log "[$host] ONLY_ADMIN=1 → 跳过 server 二进制同步"
  fi

  log "[$host] syncing admin-cli"
  # shellcheck disable=SC2086
  rsync -avz --chmod=F755 -e "ssh $SSH_OPTS" \
    "$ADMIN_BIN_OUT" "$host:$wxc_deploy_path/bin/admin-cli" || return $?

  if [[ "$only_admin" != "1" ]]; then
    log "[$host] syncing control script"
    # shellcheck disable=SC2086
    rsync -avz --chmod=F755 -e "ssh $SSH_OPTS" \
      "$CONTROL_SCRIPT" "$host:$wxc_deploy_path/scripts/server.sh" || return $?

    if [[ -n "${wxc_env_file:-}" ]]; then
      sync_env_file "$host" || return $?
    else
      log "[$host] 未提供 wxc_env_file → 沿用目标机上现有的 .env"
    fi

    log "[$host] restarting service"
    # shellcheck disable=SC2086
    ssh $SSH_OPTS "$host" \
      "bash '$wxc_deploy_path/scripts/server.sh' restart" || return $?

    # 只有 server 真的重启成功才记录 revision —— 否则下次的 SQL 比对基准会错。
    # shellcheck disable=SC2086
    ssh $SSH_OPTS "$host" \
      "printf '%s' '$( cd "$REPO_ROOT" && git rev-parse HEAD )' > '$wxc_deploy_path/$DEPLOYED_REV_FILE'" || return $?

    if [[ -n "${wxc_config_version:-}" ]]; then
      # shellcheck disable=SC2086
      ssh $SSH_OPTS "$host" \
        "printf '%s' '$wxc_config_version' > '$wxc_deploy_path/$DEPLOYED_CONFIG_FILE'" || return $?
    fi
  else
    log "[$host] ONLY_ADMIN=1 → 跳过控制脚本同步与服务重启"
  fi
}

# --- 多台扇出 -----------------------------------------------------------------
# 逐台部署；单台失败不中断其它台，结尾按失败数 die。需先调 parse_hosts。
deploy_all() {
  local host
  declare -a FAILED=()
  for host in "${TARGETS[@]}"; do
    if deploy_to_host "$host"; then
      log "[$host] deploy complete"
    else
      log "ERROR: [$host] deploy failed" >&2
      FAILED+=("$host")
    fi
  done

  if [[ ${#FAILED[@]} -gt 0 ]]; then
    die "deploy failed on ${#FAILED[@]}/${#TARGETS[@]} host(s): ${FAILED[*]}"
  fi
  log "deploy complete on all ${#TARGETS[@]} host(s)"
}
