#!/bin/sh
# runner 入口：只读挂载的客户端配置复制进容器自身（不写宿主），再启动服务。
set -e

if [ -d /mnt/claude ] && [ -n "$(ls -A /mnt/claude 2>/dev/null)" ]; then
    mkdir -p "$HOME/.claude"
    cp -a /mnt/claude/. "$HOME/.claude/" 2>/dev/null || true
fi
if [ -f /mnt/claude.json ]; then
    cp /mnt/claude.json "$HOME/.claude.json" 2>/dev/null || true
fi
if [ -d /mnt/pi ] && [ -n "$(ls -A /mnt/pi 2>/dev/null)" ]; then
    mkdir -p "$HOME/.pi"
    cp -a /mnt/pi/. "$HOME/.pi/" 2>/dev/null || true
fi

# 宿主 settings.json 常把 ANTHROPIC_BASE_URL 指向 127.0.0.1 网关；容器里那份
# 指回自己。只在显式给出 CTF_CLAUDE_BASE_URL 时改写副本，宿主文件不受影响。
if [ -n "${CTF_CLAUDE_BASE_URL:-}" ] && [ -f "$HOME/.claude/settings.json" ]; then
    node -e '
      const fs = require("fs");
      const p = process.env.HOME + "/.claude/settings.json";
      const j = JSON.parse(fs.readFileSync(p, "utf8"));
      j.env = j.env || {};
      j.env.ANTHROPIC_BASE_URL = process.env.CTF_CLAUDE_BASE_URL;
      fs.writeFileSync(p, JSON.stringify(j, null, 2));
    '
fi

cd /app
exec ./start.sh -addr :8787 -data /app/data -proxy ""
