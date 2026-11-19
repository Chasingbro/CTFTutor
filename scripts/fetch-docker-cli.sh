#!/usr/bin/env bash
# 一次性 provisioning：下载 Linux 静态 docker CLI 到 dist/docker-cli/docker，
# 供 Docker 验收栈（scripts/start.sh）的 app 容器经 docker.sock 拉起 VPN sidecar。
# golang 底座镜像不带 docker CLI；dev 栈后端跑宿主、用宿主 docker，不需要本脚本。
# 只取 CLI 二进制（不含 dockerd），约几 MB；下载走环境代理。幂等：已存在则跳过。
set -euo pipefail
cd "$(dirname "$0")/.."

VERSION="${CTF_DOCKER_CLI_VERSION:-27.5.1}"
DEST="dist/docker-cli/docker"
if [ -f "$DEST" ]; then
	echo "[fetch-docker-cli] 已存在 $DEST，跳过（删除后可重新下载）"
	exit 0
fi

ARCH="$(uname -m)"
case "$ARCH" in
	x86_64|amd64) ARCH=x86_64 ;;
	aarch64|arm64) ARCH=aarch64 ;;
	*) echo "[fetch-docker-cli] 不支持的架构 $ARCH" >&2; exit 1 ;;
esac
URL="https://download.docker.com/linux/static/stable/$ARCH/docker-$VERSION.tgz"

mkdir -p dist/docker-cli
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
echo "[fetch-docker-cli] 下载 $URL"
curl -fsSL --retry 3 -o "$TMP/docker.tgz" "$URL"
# 静态包内是 docker/ 目录，只取 CLI 本体 docker/docker。
tar -xzf "$TMP/docker.tgz" -C "$TMP" docker/docker
mv "$TMP/docker/docker" "$DEST"
chmod +x "$DEST"
echo "[fetch-docker-cli] 就绪：$DEST（$("$DEST" --version 2>/dev/null || echo 'Linux ELF，宿主机无法直接执行属正常')）"