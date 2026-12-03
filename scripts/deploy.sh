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
#   wxc_tag          当前检出的发布注解 tag（vX.Y.Z-YYYYMMDD）。用它标记服务版本，
#                    有本版增量时先执行再部署。手工无 tag 部署继续使用 git describe。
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

# 检出由 Jenkins Git 插件负责。本地按完整 ref 校验，允许多个 tag 指向同一提交。
if [[ -n "${wxc_tag:-}" ]]; then
  [[ "$wxc_tag" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)-[0-9]{8}$ ]] || die 'wxc_tag 必须是 vX.Y.Z-YYYYMMDD'
  TAG_DATE="${wxc_tag##*-}"
  DATE_INPUT="${TAG_DATE:0:4}-${TAG_DATE:4:2}-${TAG_DATE:6:2}"
  PARSED_DATE=$(date -u -d "$DATE_INPUT" +%Y%m%d 2>/dev/null || date -j -u -f '%Y-%m-%d' "$DATE_INPUT" +%Y%m%d 2>/dev/null) || die '发布 tag 日期无效'
  [[ "$PARSED_DATE" == "$TAG_DATE" && "${TAG_DATE:0:4}" != 0000 ]] || die '发布 tag 日期无效'
  TAG_REF="refs/tags/$wxc_tag"
  [[ "$(git -C "$REPO_ROOT" cat-file -t "$TAG_REF")" == tag ]] || die 'wxc_tag 必须指向注解 tag'
  [[ "$(git -C "$REPO_ROOT" rev-parse "${TAG_REF}^{commit}")" == "$(git -C "$REPO_ROOT" rev-parse HEAD)" ]] || die '工作区 HEAD 与发布 tag 不符'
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
if [[ "$ONLY_ADMIN" != "1" && -n "${wxc_tag:-}" ]]; then
  deploy_release_sql
fi
deploy_all
