#!/bin/sh
# runner 入口：把只读源里已声明的客户端配置复制进容器自身，再启动服务。
# 只处理下面 FILES 列出的四个文件，不整目录复制；缺失即跳过，存在但不可用则
# 非零退出并指出具体文件，不把复制失败当客户端就绪（KTD5）。
set -eu

SRC="${CTF_CONFIG_SRC:-/mnt/client-config}"
# 声明清单：<源相对路径>:<目标相对 $HOME 的路径>
FILES="claude/settings.json:.claude/settings.json
claude/.claude.json:.claude.json
pi/agent/auth.json:.pi/agent/auth.json
pi/agent/settings.json:.pi/agent/settings.json"

fail() {
    echo "client config: $*" >&2
    exit 1
}

found=0
copied=0
for pair in $FILES; do
    rel_src=${pair%%:*}
    rel_dst=${pair##*:}
    src="$SRC/$rel_src"
    dst="$HOME/$rel_dst"

    [ -e "$src" ] || continue
    found=$((found + 1))
    [ -f "$src" ] || fail "$rel_src 不是普通文件"
    [ -r "$src" ] || fail "$rel_src 不可读"
    node -e 'JSON.parse(require("fs").readFileSync(process.argv[1], "utf8"))' "$src" >/dev/null 2>&1 \
        || fail "$rel_src 不是合法 JSON"

    dir=$(dirname "$dst")
    mkdir -p "$dir" || fail "无法创建目录 $dir"
    # 从叶子到 $HOME 的每一层都收紧到 0700；只影响本次复制涉及的目录。
    walk=$dir
    while [ "$walk" != "$HOME" ] && [ "$walk" != "/" ] && [ "$walk" != "." ]; do
        chmod 700 "$walk" || fail "无法把 $walk 设为 0700"
        walk=$(dirname "$walk")
    done
    cp "$src" "$dst" || fail "复制 $rel_src 失败"
    chmod 600 "$dst" || fail "无法把 ~/$rel_dst 设为 0600"
    copied=$((copied + 1))
    echo "client config: $rel_src -> ~/$rel_dst"
done

# 宿主 settings.json 常把 ANTHROPIC_BASE_URL 指向本机网关；容器里的 127.0.0.1 是
# 自己，因此只在显式给出 CTF_CLAUDE_BASE_URL 时改写副本，宿主文件不受影响。
if [ -n "${CTF_CLAUDE_BASE_URL:-}" ] && [ -f "$HOME/.claude/settings.json" ]; then
    node -e '
      const fs = require("fs");
      const file = process.argv[1];
      const settings = JSON.parse(fs.readFileSync(file, "utf8"));
      settings.env = settings.env || {};
      settings.env.ANTHROPIC_BASE_URL = process.argv[2];
      fs.writeFileSync(file, JSON.stringify(settings, null, 2) + "\n", { mode: 0o600 });
    ' "$HOME/.claude/settings.json" "$CTF_CLAUDE_BASE_URL" \
        || fail "改写 ~/.claude/settings.json 的 ANTHROPIC_BASE_URL 失败"
    echo "client config: ANTHROPIC_BASE_URL 已改写（仅副本）"
fi

if [ "$found" -eq 0 ]; then
    echo "client config: none"
else
    echo "client config: 复制 $copied 个文件"
fi

cd /app
exec ./start.sh -addr :8787 -data /app/data -proxy ""
