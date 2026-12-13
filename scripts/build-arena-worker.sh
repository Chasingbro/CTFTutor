#!/usr/bin/env bash
# 构建 Arena Harness 托管用的 worker 镜像：交叉编译 ctftutor-worker，叠在冻结的
# 工具链底座上。契约见 docs/arena-image-contract.md。
#
#   scripts/build-arena-worker.sh                    # 构建并打本地标签
#   scripts/build-arena-worker.sh --base <镜像>      # 换工具链底座
#   scripts/build-arena-worker.sh --tag <tag>        # 指定镜像 tag
#   scripts/build-arena-worker.sh --push <仓库前缀>  # 构建后推送到指定仓库
#
# 默认底座 ctf-toolbox-slim:stage-20261204（本机自建，见 docs/deploy.md），
# 默认 tag ctftutor-arena-worker:<提交短哈希>[-dirty]。推送是对外发布，须显式 --push。
set -euo pipefail
cd "$(dirname "$0")/.."

BASE="ctf-toolbox-slim:stage-20261204"
TAG=""
PUSH=""

usage() {
    sed -n '2,10p' "$0" | sed 's/^# \{0,1\}//'
}

while [ "$#" -gt 0 ]; do
    case "$1" in
        --base) BASE="$2"; shift 2 ;;
        --tag) TAG="$2"; shift 2 ;;
        --push) PUSH="$2"; shift 2 ;;
        -h|--help) usage; exit 0 ;;
        *) echo "未知参数: $1" >&2; exit 2 ;;
    esac
done

for tool in git go docker; do
    command -v "$tool" >/dev/null 2>&1 || { echo "缺少 $tool，无法构建" >&2; exit 4; }
done

# 只把 worker 自身的输入纳入脏检查：文档、前端改动不影响镜像身份。
SUFFIX="$(git rev-parse --short=12 HEAD)"
if [ -n "$(git status --porcelain -- cmd/ctftutor-worker worker executor platform/solver go.mod go.sum third_party deploy/arena)" ]; then
    SUFFIX="$SUFFIX-dirty"
fi
[ -n "$TAG" ] || TAG="ctftutor-arena-worker:$SUFFIX"

OUT="dist/arena-worker"
# Dockerfile 会 COPY skills/ 与 kb-corpus/ 进镜像（离线知识库），构建前先暂存进 context。
rm -rf "$OUT/skills" "$OUT/kb-corpus"
mkdir -p "$OUT/kb-corpus"
cp -r skills "$OUT/skills"
if [ -f "dist/kb-corpus/corpus.jsonl" ]; then
    cp "dist/kb-corpus/corpus.jsonl" "$OUT/kb-corpus/corpus.jsonl"
fi
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath \
    -ldflags "-s -w -buildid=" -o "$OUT/ctftutor-worker" ./cmd/ctftutor-worker

docker build --build-arg BASE="$BASE" -f deploy/arena/Dockerfile -t "$TAG" "$OUT"
docker image inspect "$TAG" --format 'built {{.RepoTags}} id={{.Id}} size={{.Size}}'

if [ -n "$PUSH" ]; then
    REMOTE="$PUSH/${TAG%%:*}:${TAG##*:}"
    docker tag "$TAG" "$REMOTE"
    docker push "$REMOTE"
fi
