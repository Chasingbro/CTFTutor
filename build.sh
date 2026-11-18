#!/usr/bin/env bash
# CTFTutor 单目标构建入口（供 scripts/start.sh --no-image 快速迭代路径使用）。
# 正式运行镜像走多阶段 Dockerfile（docker compose build），不在这里打包。
#
# 用法：
#   ./build.sh                        编译当前系统当前架构（内嵌前端）
#   ./build.sh --target linux/amd64   编译一个指定目标
#
# 环境变量：
#   ARTEX_BUILD_VERSION=v0.3.3        注入二进制的版本号（默认 git describe）
#   ARTEX_OUTPUT=/path/to/artex       显式二进制输出路径
#   ARTEX_OUTPUT_DIR=dist             默认输出目录
#   ARTEX_SKIP_FRONTEND=1             复用已有 server/webui/dist
#   ARTEX_SKIP_NPM_CI=1               重建前端时跳过 npm ci
set -euo pipefail

cd "$(cd "$(dirname "$0")" && pwd)"

info() { printf '\033[36m[*]\033[0m %s\n' "$*"; }
ok() { printf '\033[32m[+]\033[0m %s\n' "$*"; }
die() { printf '\033[31m[x]\033[0m %s\n' "$*" >&2; exit 1; }

usage() {
  cat <<'EOF'
用法：
  ./build.sh                         编译当前系统当前架构
  ./build.sh --target linux/amd64    编译一个指定目标
  ./build.sh --help                  显示帮助
EOF
}

TARGET_OS=""
TARGET_ARCH=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --target)
      [ "$#" -ge 2 ] || die "--target 需要 OS/ARCH 参数"
      case "$2" in
        */*) TARGET_OS="${2%%/*}"; TARGET_ARCH="${2##*/}" ;;
        *) die "目标必须是 OS/ARCH，例如 linux/amd64" ;;
      esac
      shift 2
      ;;
    --help|-h) usage; exit 0 ;;
    *) die "未知参数：$1（使用 --help 查看用法）" ;;
  esac
done

command -v go >/dev/null 2>&1 || die "未检测到 Go（项目需要 Go 1.26 或更高版本）"

if [ -z "${ARTEX_BUILD_VERSION:-}" ]; then
  if command -v git >/dev/null 2>&1 && git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
    ARTEX_BUILD_VERSION="$(git describe --tags --always --dirty)"
  else
    ARTEX_BUILD_VERSION="dev"
  fi
fi
ARTEX_BUILD_VERSION="${ARTEX_BUILD_VERSION#v}"
ARTEX_OUTPUT_DIR="${ARTEX_OUTPUT_DIR:-dist}"

if [ "${ARTEX_SKIP_FRONTEND:-0}" = "1" ]; then
  [ -d server/webui/dist ] || die "ARTEX_SKIP_FRONTEND=1 但 server/webui/dist 不存在"
else
  command -v npm >/dev/null 2>&1 || die "未检测到 npm（前端静态构建需要 Node.js/npm）"
  command -v rsync >/dev/null 2>&1 || die "未检测到 rsync"
  info "构建前端静态资源"
  if [ "${ARTEX_SKIP_NPM_CI:-0}" != "1" ]; then
    (cd web && npm ci)
  fi
  (cd web && npm run build:static)
  info "同步前端资源到 server/webui/dist"
  mkdir -p server/webui/dist
  rsync -a --delete web/out/ server/webui/dist/
fi

goos="${TARGET_OS:-$(go env GOOS)}"
goarch="${TARGET_ARCH:-$(go env GOARCH)}"
case "$goos" in
  linux|darwin|windows) ;;
  *) die "不支持的系统：$goos（支持 linux、darwin、windows）" ;;
esac

binary_name="artex"
[ "$goos" = "windows" ] && binary_name="artex.exe"
output="${ARTEX_OUTPUT:-${ARTEX_OUTPUT_DIR}/artex-${goos}-${goarch}/${binary_name}}"
mkdir -p "$(dirname "$output")"

info "编译 ${goos}/${goarch}，版本 ${ARTEX_BUILD_VERSION}"
CGO_ENABLED=0 \
GOOS="$goos" \
GOARCH="$goarch" \
go build \
  -tags embedui \
  -trimpath \
  -ldflags "-s -w -buildid= -X main.version=${ARTEX_BUILD_VERSION}" \
  -o "$output" \
  ./cmd/artex

if command -v file >/dev/null 2>&1; then file "$output"; fi
ok "编译完成：$output"