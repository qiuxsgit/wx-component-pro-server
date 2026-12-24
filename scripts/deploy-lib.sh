#!/usr/bin/env bash
#
# deploy-lib.sh — 构建、版本 SQL 和逐台部署共用的函数库。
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
#   wxc_env_file     要下发到目标机 $wxc_deploy_path/.env 的配置文件（由调用方——CI 或人工——准备）；
#                    不给则沿用目标机现有 .env。ONLY_ADMIN=1 时不下发
#   wxc_config_dir   要下发的整个配置目录（如 .env、.lb.conf），顶层文件逐个同步到 $wxc_deploy_path/，
#                    不删目标机上目录里没有的文件；必须含 .env。与 wxc_env_file 二选一。ONLY_ADMIN=1 时不下发
#   wxc_config_version  该配置的版本标识（任意字符串，如 v3），写进目标机 .deployed-config-version，仅用于记录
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
# 同理，记录这台的 .env 用的是哪个配置版本标识（如 v3）。只有真的下发了配置时才写。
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

# --- 配置文件（由调用方准备）---------------------------------------------------------
#
# 调用方（CI 或人工）把准备好的 .env 路径放进 wxc_env_file，或把整个配置目录放进 wxc_config_dir（二选一）；
# 手工跑本脚本两个都不给时沿用目标机现有配置。

sha256_hex() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum | cut -d' ' -f1; else shasum -a 256 | cut -d' ' -f1; fi
}

env_key_value() { sed -n 's/^CONFIG_ENCRYPTION_KEY=//p' "$1" | tail -n 1; }

# 构建之前就查：一份缺主密钥的配置要等 go build 跑完才报出来没有意义。
check_env_file() {
  [[ -n "${wxc_env_file:-}" ]] || return 0
  [[ -f "$wxc_env_file" && -s "$wxc_env_file" ]] || die "wxc_env_file 不存在或为空：$wxc_env_file"
  [[ -n "$(env_key_value "$wxc_env_file")" ]] || die "wxc_env_file 里没有 CONFIG_ENCRYPTION_KEY —— server 与 admin-cli 都起不来"
  log "config: ${wxc_env_file}（版本 ${wxc_config_version:-未知}）"
}

# wxc_config_dir 校验通过后的顶层文件名，sync_config_dir 按它逐个同步。
CONFIG_DIR_FILES=()

# 同 check_env_file，构建之前就查整个目录。只报文件名（名字不是秘密），绝不回显内容。
# 只收顶层普通文件：子目录与符号链接一律拒绝 —— 前者 rsync 不会按预期铺开，后者会把构建机上
# 链接指向的任意文件发出去。部署自己管的名字（bin、scripts、logs、run、data、.deployed-*）
# 与每台专属的 .env.host 也拒绝，免得一份配置把它们盖掉。
check_config_dir() {
  [[ -n "${wxc_config_dir:-}" ]] || return 0
  [[ -z "${wxc_env_file:-}" ]] || die "wxc_config_dir 与 wxc_env_file 只能给一个（.env 已包含在配置目录里）"

  # 正则放进变量再引用：bash 3.2 与 4+ 对 =~ 右侧引号的处理不同，这样写两边一致
  local dir="${wxc_config_dir%/}" entry name name_re='^[A-Za-z0-9._-]+$'
  [[ -n "$dir" && -d "$dir" ]] || die "wxc_config_dir 不是目录：${wxc_config_dir}"

  CONFIG_DIR_FILES=()
  for entry in "$dir"/* "$dir"/.*; do
    name="${entry##*/}"
    case "$name" in .|..) continue ;; esac
    # 没匹配上的通配符会原样留下（如字面量 *），它并不存在
    [[ -e "$entry" || -L "$entry" ]] || continue

    [[ ! -L "$entry" ]] || die "wxc_config_dir 里的 ${name} 是符号链接，只接受普通文件"
    [[ -f "$entry" ]] || die "wxc_config_dir 里的 ${name} 不是普通文件（不接受子目录）"
    [[ "$name" =~ $name_re ]] || die "wxc_config_dir 里的文件名不合法：${name}（只允许 A-Z a-z 0-9 . _ -）"
    case "$name" in
      bin|scripts|logs|run|data|.env.host|.deployed-*)
        die "wxc_config_dir 里的 ${name} 是部署保留的名字，不能由配置下发" ;;
    esac
    CONFIG_DIR_FILES+=("$name")
  done

  [[ -f "$dir/.env" && -s "$dir/.env" ]] || die "wxc_config_dir 里没有 .env 或 .env 为空：${wxc_config_dir}"
  [[ -n "$(env_key_value "$dir/.env")" ]] || die "wxc_config_dir 的 .env 里没有 CONFIG_ENCRYPTION_KEY —— server 与 admin-cli 都起不来"
  log "config dir: ${wxc_config_dir}（版本 ${wxc_config_version:-未知}）：${CONFIG_DIR_FILES[*]}"
}

# [重要] 先比对主密钥再覆盖。CONFIG_ENCRYPTION_KEY 一旦与库里密文对不上，
# 新进程启动即失败（setup.Prepare 解不开 system_config），而旧进程已被 stop 掉 ——
# 在新配置里误改一次主密钥就是两台一起停服。所以目标机已有主密钥且与新配置不同时**拒绝覆盖**。
# 只比 sha256，两边的值都不出现在日志里。
# 确属有意更换（例如尚未走 /setup 就发现填错）：先删目标机上的 .env，或设 wxc_allow_key_change=1。
# 用法：guard_master_key <host> <本地新 .env 路径>；返回非 0 即不得覆盖。
guard_master_key() {
  local host="$1" new_env="$2" local_digest remote_digest
  local_digest="$(env_key_value "$new_env" | tr -d '\n' | sha256_hex)"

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
      log "ERROR: [$host] 新配置里的 CONFIG_ENCRYPTION_KEY 与目标机现有的不同，拒绝覆盖 .env（服务未重启）" >&2
      log "ERROR: [$host] 确属有意更换：删掉 $wxc_deploy_path/.env 后重跑，或设 wxc_allow_key_change=1" >&2
      return 1
    fi
    log "[$host] WARN: 主密钥变更（wxc_allow_key_change=1），已初始化的库将无法解密 system_config"
  fi
}

sync_env_file() {
  local host="$1"

  log "[$host] syncing .env (${wxc_config_version:-未标版本})"
  # rsync 先写临时文件再 rename，server.sh 不会读到写了一半的 .env。
  # shellcheck disable=SC2086
  rsync -az --chmod=F600 -e "ssh $SSH_OPTS" \
    "$wxc_env_file" "$host:$wxc_deploy_path/.env" || return $?
}

# 整个配置目录：先用目录里的 .env 过主密钥守卫，再把 check_config_dir 列出的文件一次 rsync 过去。
# 逐个列文件而不是传「目录/」：后者会把本地目录的属主与权限套到 $wxc_deploy_path 本身上。
# 刻意**不加 --delete**：目标机上目录里没有的文件（.env.host、.deployed-*、bin 等）原样保留。
sync_config_dir() {
  local host="$1" dir="${wxc_config_dir%/}" name
  [[ ${#CONFIG_DIR_FILES[@]} -gt 0 ]] || check_config_dir

  local -a srcs=()
  for name in "${CONFIG_DIR_FILES[@]}"; do
    srcs+=("$dir/$name")
  done

  log "[$host] syncing config dir (${wxc_config_version:-未标版本}): ${CONFIG_DIR_FILES[*]}"
  # shellcheck disable=SC2086
  rsync -az --chmod=F600 -e "ssh $SSH_OPTS" \
    "${srcs[@]}" "$host:$wxc_deploy_path/" || return $?
}

# 只取本次 tag 的 SQL。临时打包的 .env 与部署使用同一份，执行成功后才下发正式文件。
deploy_release_sql() (
  local path="sqls/release/${wxc_tag%-*}.sql" entry host stage remote env_file
  entry=$(git -C "$REPO_ROOT" ls-tree HEAD -- "$path")
  if [[ -z "$entry" ]]; then
    log "tag ${wxc_tag} 无 ${path}，跳过 SQL"
    return
  fi
  [[ "$entry" == '100644 blob '* || "$entry" == '100755 blob '* ]] || die "$path 必须是普通文件"

  umask 077
  stage=$(mktemp -d)
  trap 'rm -rf -- "$stage"' EXIT
  git -C "$REPO_ROOT" cat-file blob "HEAD:$path" > "$stage/release.sql"
  local -a files=(release.sql)
  env_file="${wxc_env_file:-}"
  if [[ -n "${wxc_config_dir:-}" ]]; then
    env_file="${wxc_config_dir%/}/.env"
  fi
  if [[ -n "$env_file" ]]; then
    for host in "${TARGETS[@]}"; do
      guard_master_key "$host" "$env_file"
    done
    cp "$env_file" "$stage/.env"
    files+=(.env)
  fi

  remote=$(cat <<'REMOTE'
set -euo pipefail
umask 077
stage=$(mktemp -d)
trap 'rm -rf -- "$stage"' EXIT
trap 'exit 1' HUP INT TERM
tar -xf - -C "$stage" --no-same-owner --no-same-permissions
if [[ ! -f "$stage/.env" ]]; then
  cp -- "$1/.env" "$stage/.env"
fi
# 与 server.sh 一样用 Bash 加载 .env，再加载本机覆盖。
APP_DIR="${APP_DIR:-$1}"
HOST_ENV_FILE="${HOST_ENV_FILE:-$APP_DIR/.env.host}"
set -a
source "$stage/.env"
if [[ -f "$HOST_ENV_FILE" ]]; then
  source "$HOST_ENV_FILE"
fi
set +a
# CLI 直接使用上面导出的环境，避免 dotenv 再解析一次。
: > "$stage/empty.env"
ENV_FILE="$stage/empty.env" "$stage/admin-cli" execute-sql --file "$stage/release.sql"
REMOTE
)
  remote=${remote//\'/\'\\\'\'}
  local deploy_path=${wxc_deploy_path//\'/\'\\\'\'}
  host=${TARGETS[0]}
  log "[$host] 执行 ${path}（${wxc_tag}）"
  # shellcheck disable=SC2086
  tar -cf - -C "$REPO_ROOT/bin" admin-cli -C "$stage" "${files[@]}" \
    | ssh $SSH_OPTS -- "$host" "bash -c '$remote' -- '$deploy_path'"
)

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
    # Check the incoming key before taking a healthy instance out of rotation.
    if [[ -n "${wxc_config_dir:-}" ]]; then
      guard_master_key "$host" "${wxc_config_dir%/}/.env" || return $?
    elif [[ -n "${wxc_env_file:-}" ]]; then
      guard_master_key "$host" "$wxc_env_file" || return $?
    fi
    log "[$host] draining and stopping before rsync"
    # On a first install there is no control script or running service yet.
    # shellcheck disable=SC2086
    ssh $SSH_OPTS "$host" \
      "cd '$wxc_deploy_path' && if [ -f scripts/server.sh ]; then bash scripts/server.sh stop; else test ! -s run/server.pid; fi" || return $?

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

    if [[ -n "${wxc_config_dir:-}" ]]; then
      sync_config_dir "$host" || return $?
    elif [[ -n "${wxc_env_file:-}" ]]; then
      sync_env_file "$host" || return $?
    else
      log "[$host] 未提供 wxc_env_file / wxc_config_dir → 沿用目标机上现有的配置"
    fi

    log "[$host] starting service and checking health"
    # shellcheck disable=SC2086
    ssh $SSH_OPTS "$host" \
      "cd '$wxc_deploy_path' && bash scripts/server.sh start && bash scripts/server.sh status" || return $?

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

# 先确认当前实例已健康回流，再摘下一台。
deploy_all() {
  local host
  for host in "${TARGETS[@]}"; do
    deploy_to_host "$host" || die "[$host] deploy failed; remaining hosts left untouched"
    log "[$host] deploy complete"
  done
  log "deploy complete on all ${#TARGETS[@]} host(s)"
}
