#!/usr/bin/env bash
# 日常开发：本机 Go 后端(:9787) + 流量代理(:9788) + Next dev 前端(:5174)。
# 端口约定：上游 ARTEX 占 8787/8788/5173，CTFTutor 用 9787/9788/5174，可并行运行。
# 同机再跑一份副本时用 CTF_DEV_HTTP_PORT / CTF_DEV_PROXY_PORT / CTF_DEV_WEB_PORT 换段。
# 前端 /api 反代到后端；数据库用 ctftutor-postgres 容器（127.0.0.1:5433）。
# 单二进制（前端内嵌）验收方式见 scripts/start.sh，不走这个脚本。
set -euo pipefail
cd "$(dirname "$0")"

HTTP_PORT="${CTF_DEV_HTTP_PORT:-9787}"
PROXY_PORT="${CTF_DEV_PROXY_PORT:-9788}"
WEB_PORT="${CTF_DEV_WEB_PORT:-5174}"
export AUTOPENTEST_API="${AUTOPENTEST_API:-http://127.0.0.1:$HTTP_PORT}"
export NEXT_PUBLIC_SSE_BASE="${NEXT_PUBLIC_SSE_BASE-http://127.0.0.1:$HTTP_PORT}"

# 旧会话可能残留指向不存在目录的 GOROOT（例如 C:\Program Files\Go）。
if [ -n "${GOROOT:-}" ] && [ ! -d "$GOROOT" ]; then
	unset GOROOT
fi

# 本机 Go 在 C:\Tools\go，Git Bash / Qoder 的 PATH 可能还没带上。
if ! command -v go >/dev/null 2>&1; then
	for d in /c/Tools/go/bin "$HOME/go/bin"; do
		if [ -x "$d/go.exe" ] || [ -x "$d/go" ]; then
			export PATH="$d:$PATH"
			break
		fi
	done
fi
command -v go >/dev/null 2>&1 || { echo "[dev] 未找到 go：把 C:\\Tools\\go\\bin 加入 PATH 后重试" >&2; exit 1; }
command -v node >/dev/null 2>&1 || { echo "[dev] 未找到 node" >&2; exit 1; }
[ -d web/node_modules/next ] || { echo "[dev] 缺前端依赖：cd web && cmd //c npm ci" >&2; exit 1; }

# 只保留数据库容器；应用容器 ctftutor 已封存，不参与开发。
if docker inspect ctftutor-postgres >/dev/null 2>&1; then
	if [ "$(docker inspect -f '{{.State.Running}}' ctftutor-postgres)" != "true" ]; then
		echo "[dev] 启动 PostgreSQL 容器 ctftutor-postgres"
		docker start ctftutor-postgres >/dev/null
	fi
	for _ in $(seq 1 30); do
		docker exec ctftutor-postgres pg_isready -U artex -d artex >/dev/null 2>&1 && break
		sleep 1
	done
else
	echo "[dev] 警告：未找到 ctftutor-postgres；请确认 config.json 或 ARTEX_PG_DSN 指向可用 PG" >&2
fi

BACK_PID=""
FRONT_PID=""
# taskkill /T 连子进程一起收，否则 air → artex、next → worker 会留在后台占端口。
stop_pid() {
	[ -n "$1" ] || return 0
	taskkill //F //T //PID "$1" >/dev/null 2>&1 || kill "$1" 2>/dev/null || true
}
cleanup() {
	stop_pid "$BACK_PID"
	stop_pid "$FRONT_PID"
}
trap cleanup EXIT INT TERM

# 后端用 air 热重载：保存 .go 自动重编译并重启，配置见 .air.toml。
# 没装 air 就退回 go run（Go 改动需 Ctrl-C 重跑）。并发 work agent 数在「系统设置」里配置。
if ! command -v air >/dev/null 2>&1; then
	for d in "$HOME/go/bin" /c/Users/MECHREVO/go/bin; do
		if [ -x "$d/air.exe" ] || [ -x "$d/air" ]; then
			export PATH="$d:$PATH"
			break
		fi
	done
fi
if command -v air >/dev/null 2>&1; then
	BACK_HINT="air 热重载，保存 .go 自动重启"
	air -c .air.toml \
		-build.entrypoint "./artex-dev.exe" \
		-build.entrypoint "-addr" -build.entrypoint ":$HTTP_PORT" \
		-build.entrypoint "-proxy" -build.entrypoint "127.0.0.1:$PROXY_PORT" &
else
	BACK_HINT="未装 air，Go 改动需 Ctrl-C 重跑"
	go run ./cmd/artex -addr ":$HTTP_PORT" -proxy "127.0.0.1:$PROXY_PORT" &
fi
BACK_PID=$!

( cd web && exec node node_modules/next/dist/bin/next dev -p "$WEB_PORT" ) &
FRONT_PID=$!

echo "[dev] 后端 http://127.0.0.1:$HTTP_PORT  代理 127.0.0.1:$PROXY_PORT（$BACK_HINT）"
echo "[dev] 前端 http://localhost:$WEB_PORT  保存即热更新（Ctrl-C 退出）"
wait -n
echo "[dev] 有进程退出，正在停止另一个…"

