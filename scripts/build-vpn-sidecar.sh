#!/usr/bin/env bash
# 构建 VPN sidecar 镜像（WireGuard + SOCKS5 出口）。
# 用法：bash scripts/build-vpn-sidecar.sh [镜像名:标签]
set -euo pipefail
cd "$(dirname "$0")/.."
IMAGE="${1:-ctftutor-vpn-sidecar:latest}"
MSYS_NO_PATHCONV=1 docker build -t "$IMAGE" deploy/vpn-sidecar/
echo "built $IMAGE"