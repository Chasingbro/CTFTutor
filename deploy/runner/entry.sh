#!/bin/sh
# runner 入口：只读挂载的客户端配置复制进容器自身（不写宿主），再启动服务。
set -e

if [ -d /mnt/claude ] && [ -n "$(ls -A /mnt/claude 2>/dev/null)" ]; then
    mkdir -p /root/.claude
    cp -a /mnt/claude/. /root/.claude/ 2>/dev/null || true
fi
if [ -f /mnt/claude.json ]; then
    cp /mnt/claude.json /root/.claude.json 2>/dev/null || true
fi
if [ -d /mnt/pi ] && [ -n "$(ls -A /mnt/pi 2>/dev/null)" ]; then
    mkdir -p /root/.pi
    cp -a /mnt/pi/. /root/.pi/ 2>/dev/null || true
fi

cd /app
exec ./start.sh -addr :8787 -data /app/data -proxy ""
