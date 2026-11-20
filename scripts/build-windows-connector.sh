#!/usr/bin/env bash
# 构建 Windows 本机连接器：固定源码身份 + 产物摘要清单，不打包任何配置或凭据。
#
#   scripts/build-windows-connector.sh            # 交叉编译并写清单
#   scripts/build-windows-connector.sh --dry-run  # 只打印将执行的构建与身份
#
# 产物目录 dist/windows-connector/（dist/ 已在 .gitignore 中）：
#   ctftutor-connector.exe   交叉编译的 Windows/amd64 可执行文件
#   manifest-<sha>.json      源码提交、客户端版本、目标平台与 exe 的 SHA256
#   SHA256SUMS               与清单同一摘要，供分发后核对
# 产物身份只认清单；手工复制、改名或往该目录放 token/配置文件都会脱离清单。
set -euo pipefail
cd "$(dirname "$0")/.."

TARGET_OS="windows"
TARGET_ARCH="amd64"
OUT_DIR="dist/windows-connector"
BIN="ctftutor-connector.exe"
SERVICE="github.com/Chasingbro/ctftutor/cmd/ctftutor-connector"
VERSION_FILE="cmd/ctftutor-connector/main.go"
SCHEMA="ctftutor-connector-build/v1"

DRY_RUN=0

usage() {
    sed -n '2,11p' "$0" | sed 's/^# \{0,1\}//'
}

while [ "$#" -gt 0 ]; do
    case "$1" in
        --dry-run) DRY_RUN=1 ;;
        -h|--help) usage; exit 0 ;;
        *) echo "未知参数: $1" >&2; exit 2 ;;
    esac
    shift
done

for tool in git go sha256sum; do
    command -v "$tool" >/dev/null 2>&1 || { echo "缺少 $tool，无法构建" >&2; exit 4; }
done

COMMIT=$(git rev-parse HEAD)
SHORT=$(git rev-parse --short=12 HEAD)
DIRTY=false
SUFFIX="$SHORT"
# 只把连接器自身的输入纳入脏检查：文档、任务卡改动不影响产物身份。
if [ -n "$(git status --porcelain -- cmd/ctftutor-connector connector go.mod go.sum)" ]; then
    DIRTY=true
    SUFFIX="$SHORT-dirty"
fi

VERSION=$(sed -n 's/^const connectorVersion = "\([^"]*\)".*$/\1/p' "$VERSION_FILE")
if [ -z "$VERSION" ]; then
    echo "$VERSION_FILE 中未找到 connectorVersion，无法写入清单" >&2
    exit 4
fi

BUILD_ID="connector-$VERSION-$SUFFIX"
MANIFEST="$OUT_DIR/manifest-$SUFFIX.json"
BIN_PATH="$OUT_DIR/$BIN"

step() { printf '\n== %s\n' "$*"; }
run() {
    printf '   %s\n' "$*"
    [ "$DRY_RUN" = 1 ] || "$@"
}

printf '%s\n' "源码提交: $COMMIT" "脏工作区: $DIRTY" "客户端版本: $VERSION" "目标平台: $TARGET_OS/$TARGET_ARCH" "产物: $BIN_PATH"

step "交叉编译（CGO 关闭，路径已裁剪）"
run mkdir -p "$OUT_DIR"
run env CGO_ENABLED=0 GOOS="$TARGET_OS" GOARCH="$TARGET_ARCH" \
    go build -trimpath -o "$BIN_PATH" "$SERVICE"

if [ "$DRY_RUN" = 1 ]; then
    printf '\n== 未构建（--dry-run）；清单将写到 %s\n' "$MANIFEST"
    exit 0
fi

step "核对产物内嵌的构建信息"
BUILD_INFO=$(go version -m "$BIN_PATH" | tr '\t' ' ' | tr -s ' ')
for want in "GOOS=$TARGET_OS" "GOARCH=$TARGET_ARCH" "CGO_ENABLED=0" "path $SERVICE"; do
    if ! printf '%s\n' "$BUILD_INFO" | grep -qF -- "$want"; then
        echo "产物构建信息缺少 $want（产物不是本次目标，禁止分发）" >&2
        exit 5
    fi
done
printf '   %s\n' "$(printf '%s\n' "$BUILD_INFO" | grep -oE '(GOOS|GOARCH|CGO_ENABLED)=[^ ]+' | sort | tr '\n' ' ')"

step "取摘要并检查目录未混入配置/凭据"
SHA256=$(sha256sum "$BIN_PATH" | cut -d' ' -f1)
BYTES=$(wc -c < "$BIN_PATH" | tr -d ' ')
STRAY=$(find "$OUT_DIR" -maxdepth 1 -type f \
    \( -iname '*token*' -o -iname '*.env' -o -iname 'config*.json' -o -iname '*.key' -o -iname '*.pem' \) \
    | sed 's#.*/##' | grep -v '^manifest-' || true)
if [ -n "$STRAY" ]; then
    echo "产物目录混入疑似配置/凭据文件，禁止打包:" >&2
    printf '   %s\n' "$STRAY" >&2
    exit 6
fi
printf '   sha256=%s bytes=%s\n' "$SHA256" "$BYTES"

step "写清单 $MANIFEST"
TOOLCHAIN=$(go version | sed 's/^go version //')
BUILT_AT=$(date -u +%Y-%m-%dT%H:%M:%SZ)
{
    printf '{\n'
    printf '  "schema": "%s",\n' "$SCHEMA"
    printf '  "build_id": "%s",\n' "$BUILD_ID"
    printf '  "service": "cmd/ctftutor-connector",\n'
    printf '  "source": {"commit": "%s", "short": "%s", "dirty": %s, "version": "%s"},\n' \
        "$COMMIT" "$SHORT" "$DIRTY" "$VERSION"
    printf '  "target": {"goos": "%s", "goarch": "%s", "cgo": "0"},\n' "$TARGET_OS" "$TARGET_ARCH"
    printf '  "toolchain": "%s",\n' "$TOOLCHAIN"
    printf '  "artifact": {"file": "%s", "sha256": "%s", "bytes": %s},\n' "$BIN" "$SHA256" "$BYTES"
    printf '  "built_at": "%s",\n' "$BUILT_AT"
    printf '  "excluded": ["client configuration", "LLM profile secrets", "device token", "pairing code"]\n'
    printf '}\n'
} > "$MANIFEST"
printf '%s  %s\n' "$SHA256" "$BIN" > "$OUT_DIR/SHA256SUMS"

printf '\n== 完成\n'
printf '   %s\n' "build_id: $BUILD_ID" "清单: $MANIFEST"
printf '   下一步: 在本机核对 `%s version` 与清单，再运行 pair（见 docs/windows-connector.md）\n' "$BIN"
