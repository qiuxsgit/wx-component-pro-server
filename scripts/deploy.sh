#!/usr/bin/env bash
#
# deploy.sh — 唯一的部署入口：构建并 rsync 到目标机。
#
# 本服务只有**一套生产环境**，没有测试环境，因此这里也只有一条部署路径 ——
# 不区分 dev/prod，不存在两个脚本走两套逻辑然后慢慢漂移的问题。
#
# 必需环境变量（由 Jenkins job 导出）：
#   wxc_server_host  ssh 目标，逗号分隔；如 "root@web1"
#   wxc_deploy_path  每台机上的部署目录绝对路径；如 "/web/deploy/wx-component-pro-server"
#
# 可选：
#   wxc_tag          git tag 名，如 "v0.0.10-20260816"。给了就校验 HEAD 确实指向它，
#                    并把版本号锁成这个 tag；留空则用 `git describe --tags --always
#                    --dirty`（无 tag 时回落成短 commit hash，同样能反查到确切 commit）。
#                    **CI 流水线不再传它**（2026-09-13 起去掉了 RELEASE_TAG
#                    参数，固定发 master 的 HEAD）；这一支保留给「将来恢复按 tag 发布」
#                    与手工绕过流水线直接跑本脚本的情形。
#   GOOS / GOARCH    交叉编译目标；缺省 linux/amd64
#   SSH_OPTS         附加 ssh 参数；缺省 "-o BatchMode=yes"
#   BUILD_NUMBER     Jenkins 构建号
#   ONLY_ADMIN       "1" 则只构建部署 admin-cli，跳过 server 构建/同步/重启。
#                    用途：发版前先在目标机跑 sync-authorizers 这类数据处理
#   wxc_env_file     下发到目标机的 .env（由调用方——CI 或人工——准备）；不给则沿用目标机现有 .env
#   wxc_config_dir   下发整个配置目录（如 .env、.lb.conf）到目标机部署目录，不删多余文件；必须含 .env。
#                    与 wxc_env_file 二选一
#   wxc_config_version  该配置的版本标识（任意字符串，如 v3），写进目标机 .deployed-config-version，仅用于记录
#
# 目标机必须已配好免密 ssh（公钥）。

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
export SCRIPT_DIR REPO_ROOT

# shellcheck source=deploy-lib.sh
source "$SCRIPT_DIR/deploy-lib.sh"

# --- 指定了 tag 就锁定它 -------------------------------------------------------
#
# 本仓库当前**不按 tag 发布**，流水线固定发 master 的 HEAD、不设 wxc_tag，
# 所以这一整段在正常路径上不会执行。它保留给两种情形：手工绕过流水线跑本脚本，
# 以及将来恢复按 tag 发布。后者还需把工作区 HEAD 推到目标 tag（detached HEAD）——
# 走 Jenkins 的话是把 job 的 SCM "Branches to build" 配成 refs/tags/<tag>、
# 并在 "Advanced clone behaviours" 里勾上 "Fetch tags"，由 Git 插件用 job 内已绑定
# 的凭证完成 fetch + checkout。
#
# 本脚本**不自己 fetch/checkout** —— 在 shell 里走 git 拿不到 Jenkins 的凭证，
# 会撞上 "could not read Username for 'https://...'" 这个陷阱。这里只校验 HEAD
# 确实指向 wxc_tag，再把版本号锁成 tag 名。
if [[ -n "${wxc_tag:-}" ]]; then
  log "verifying HEAD is at tag $wxc_tag"
  HEAD_TAG=$( cd "$REPO_ROOT" && git describe --exact-match --tags HEAD 2>/dev/null || true )
  if [[ "$HEAD_TAG" != "$wxc_tag" ]]; then
    die "工作区 HEAD 不是 tag '$wxc_tag'（实际: ${HEAD_TAG:-未指向任何 tag}）。wxc_tag 是手工指定的：确认工作区已 checkout 到该 tag（流水线固定发 master，不会设这个变量）。"
  fi
  # 锁定版本号为 tag —— 保证二进制里的 version.Version == wxc_tag
  export wxc_version="$wxc_tag"
fi

# --- 构建与部署 ---------------------------------------------------------------
ONLY_ADMIN="${ONLY_ADMIN:-0}"
export ONLY_ADMIN

if [[ "$ONLY_ADMIN" == "1" ]]; then
  log "ONLY_ADMIN=1 → 只构建并部署 admin-cli，跳过 server 构建/同步/重启"
else
  check_env_file
  check_config_dir
  stamp_version
  build_server
fi
build_admin
parse_hosts
deploy_all
