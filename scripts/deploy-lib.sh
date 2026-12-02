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

    log "[$host] restarting service"
    # shellcheck disable=SC2086
    ssh $SSH_OPTS "$host" \
      "bash '$wxc_deploy_path/scripts/server.sh' restart" || return $?

    # 只有 server 真的重启成功才记录 revision —— 否则下次的 SQL 比对基准会错。
    # shellcheck disable=SC2086
    ssh $SSH_OPTS "$host" \
      "printf '%s' '$( cd "$REPO_ROOT" && git rev-parse HEAD )' > '$wxc_deploy_path/$DEPLOYED_REV_FILE'" || return $?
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
