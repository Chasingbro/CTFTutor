#!/usr/bin/env bash
# 按固定顺序构建本机受控实验版，并写出绑定源码身份与镜像 ID 的发布清单。
#
#   scripts/build-runner-release.sh                              # 应用 → runner → 出口组件
#   scripts/build-runner-release.sh --skip-app --app-image ctftutor:<sha>
#   scripts/build-runner-release.sh --dry-run                    # 只打印将要执行的构建
#
# 清单默认写到 dist/runner-release/manifest-<sha>.json（dist/ 已在 .gitignore 中），
# 只记录身份与版本，不含任何凭据或令牌值。
set -euo pipefail
cd "$(dirname "$0")/.."

CLAUDE_CODE_VERSION="${CLAUDE_CODE_VERSION:-2.1.326}"
PI_CLI_VERSION="${PI_CLI_VERSION:-1.5.2}"
NODE_IMAGE="node:22-bookworm"
PLATFORM="linux/amd64"
MANIFEST_DIR="dist/runner-release"

SKIP_APP=0
APP_IMAGE=""
DRY_RUN=0

usage() {
    sed -n '2,9p' "$0" | sed 's/^# \{0,1\}//'
}

while [ "$#" -gt 0 ]; do
    case "$1" in
        --skip-app) SKIP_APP=1 ;;
        --app-image) APP_IMAGE="${2:?--app-image 需要镜像引用}"; shift ;;
        --dry-run) DRY_RUN=1 ;;
        -h|--help) usage; exit 0 ;;
        *) echo "未知参数: $1" >&2; exit 2 ;;
    esac
    shift
done

if [ "$SKIP_APP" = 1 ] && [ -z "$APP_IMAGE" ]; then
    echo "--skip-app 必须显式给出 --app-image（复用已核验的应用镜像）" >&2
    exit 2
fi

COMMIT=$(git rev-parse HEAD)
SHORT=$(git rev-parse --short=12 HEAD)
DIRTY=false
if [ -n "$(git status --porcelain)" ]; then
    DIRTY=true
    SUFFIX="$SHORT-dirty"
else
    SUFFIX="$SHORT"
fi
VER="runner-release-$SUFFIX"

APP_TAG="ctftutor:$SUFFIX"
RUNNER_TAG="ctftutor-runner:$SUFFIX"
PROXY_TAG="ctftutor-egress-proxy:$SUFFIX"
FORWARD_TAG="ctftutor-model-forward:$SUFFIX"
[ -n "$APP_IMAGE" ] || APP_IMAGE="$APP_TAG"

MANIFEST="$MANIFEST_DIR/manifest-$SUFFIX.json"

step() { printf '\n== %s\n' "$*"; }
run() {
    printf '   %s\n' "$*"
    [ "$DRY_RUN" = 1 ] || "$@"
}

# 复用的应用镜像必须能对上当前源码修订与本次标签，否则不算"已核验输入"。
if [ "$SKIP_APP" = 1 ]; then
    case "$APP_IMAGE" in
        *":$SUFFIX") ;;
        *) echo "--skip-app 只接受按本次源码打标的镜像（$APP_TAG），收到 $APP_IMAGE" >&2; exit 3 ;;
    esac
    revision=$(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$APP_IMAGE")
    if [ "$revision" != "$COMMIT" ]; then
        echo "应用镜像 $APP_IMAGE 的源码修订为 '$revision'，与当前 HEAD $COMMIT 不一致" >&2
        exit 3
    fi
fi

step "source $SUFFIX (dirty=$DIRTY) ver=$VER"
step "1/4 应用镜像 $APP_IMAGE"
if [ "$SKIP_APP" = 1 ]; then
    echo "   复用已核验应用镜像"
else
    run docker build -t "$APP_TAG" \
        --build-arg "VER=$VER" --build-arg "GIT_SHA=$COMMIT" \
        --platform "$PLATFORM" -f Dockerfile .
fi

step "2/4 runner 镜像 $RUNNER_TAG（输入 $APP_IMAGE）"
run docker build -t "$RUNNER_TAG" \
    --build-arg "APP_IMAGE=$APP_IMAGE" \
    --build-arg "GIT_SHA=$COMMIT" --build-arg "VER=$VER" \
    --build-arg "CLAUDE_CODE_VERSION=$CLAUDE_CODE_VERSION" \
    --build-arg "PI_CLI_VERSION=$PI_CLI_VERSION" \
    --platform "$PLATFORM" -f deploy/runner/Dockerfile .

step "3/4 egress 代理 $PROXY_TAG"
run docker build -t "$PROXY_TAG" \
    --build-arg "GIT_SHA=$COMMIT" --platform "$PLATFORM" \
    -f deploy/runner/Dockerfile.proxy .

step "4/4 模型转发 $FORWARD_TAG"
run docker build -t "$FORWARD_TAG" \
    --build-arg "GIT_SHA=$COMMIT" --platform "$PLATFORM" \
    -f deploy/runner/Dockerfile.forwarder .

if [ "$DRY_RUN" = 1 ]; then
    echo
    echo "--dry-run：未构建、未写清单（清单会写到 $MANIFEST）"
    exit 0
fi

step "核对镜像身份并写清单 $MANIFEST"
mkdir -p "$MANIFEST_DIR"

image_id() { docker image inspect --format '{{.Id}}' "$1"; }
image_digests() { docker image inspect --format '{{json .RepoDigests}}' "$1"; }
node_version=$(docker run --rm "$NODE_IMAGE" node -v | tr -d '\r')
compose_digest=$(CTF_RUNNER_IMAGE="$RUNNER_TAG" CTF_EGRESS_IMAGE="$PROXY_TAG" \
    CTF_MODEL_FORWARD_IMAGE="$FORWARD_TAG" \
    node scripts/check-runner-release.mjs --compose-digest)

write_image() {
    printf '    "%s": {\n      "tag": "%s",\n      "id": "%s",\n      "repoDigests": %s\n    }' \
        "$1" "$2" "$(image_id "$2")" "$(image_digests "$2")"
}

{
    printf '{\n'
    printf '  "schema": "ctftutor-runner-release/v1",\n'
    printf '  "release": "local-controlled-experimental",\n'
    printf '  "source": {"sha": "%s", "commit": "%s", "dirty": %s, "ver": "%s"},\n' "$SUFFIX" "$COMMIT" "$DIRTY" "$VER"
    printf '  "platform": "%s",\n' "$PLATFORM"
    printf '  "buildArgs": {"VER": "%s", "GIT_SHA": "%s", "CLAUDE_CODE_VERSION": "%s", "PI_CLI_VERSION": "%s"},\n' \
        "$VER" "$COMMIT" "$CLAUDE_CODE_VERSION" "$PI_CLI_VERSION"
    printf '  "images": {\n'
    write_image app "$APP_IMAGE"; printf ',\n'
    write_image runner "$RUNNER_TAG"; printf ',\n'
    write_image egressProxy "$PROXY_TAG"; printf ',\n'
    write_image modelForward "$FORWARD_TAG"; printf '\n'
    printf '  },\n'
    printf '  "clients": {"node": "%s", "claude": "%s", "pi": "%s"},\n' "$node_version" "$CLAUDE_CODE_VERSION" "$PI_CLI_VERSION"
    printf '  "compose": {"file": "deploy/runner/docker-compose.runner.yml", "sha256": "%s"}\n' "$compose_digest"
    printf '}\n'
} > "$MANIFEST"

node -e 'JSON.parse(require("fs").readFileSync(process.argv[1], "utf8"))' "$MANIFEST"
echo "清单已写入 $MANIFEST"

node scripts/check-runner-release.mjs --manifest "$MANIFEST" | tail -3
