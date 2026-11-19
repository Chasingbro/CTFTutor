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

validate_port() {
	case "$2" in
		''|0*|*[!0-9]*) echo "[dev] $1 必须是 1024–65535 的端口号：$2" >&2; exit 2 ;;
	esac
	[ "${#2}" -le 5 ] || { echo "[dev] $1 端口号超出范围" >&2; exit 2; }
	local numeric_port
	numeric_port=$((10#$2))
	if [ "$numeric_port" -lt 1024 ] || [ "$numeric_port" -gt 65535 ] || [ "$numeric_port" -eq 8787 ] || [ "$numeric_port" -eq 8788 ]; then
		echo "[dev] $1 端口无效或与上游 ARTEX 端口冲突：$2" >&2
		exit 2
	fi
}
validate_port CTF_DEV_HTTP_PORT "$HTTP_PORT"
validate_port CTF_DEV_PROXY_PORT "$PROXY_PORT"
validate_port CTF_DEV_WEB_PORT "$WEB_PORT"
if [ "$HTTP_PORT" = "$PROXY_PORT" ] || [ "$HTTP_PORT" = "$WEB_PORT" ] || [ "$PROXY_PORT" = "$WEB_PORT" ]; then
	echo "[dev] HTTP、代理和前端端口必须互不相同" >&2
	exit 2
fi

export AUTOPENTEST_API="${AUTOPENTEST_API:-http://127.0.0.1:$HTTP_PORT}"
export NEXT_PUBLIC_SSE_BASE="${NEXT_PUBLIC_SSE_BASE-http://127.0.0.1:$HTTP_PORT}"

# VPN sidecar（dev 栈）：后端跑宿主，经宿主 docker 拉起 sidecar，SOCKS 仅发布到宿主回环。
# 下列环境变量按需 export 即可（本脚本不强制设置，缺省值见 server/vpn.go）：
#   CTF_VPN_SECRETS_DIR     配置读写目录，缺省 <keyDir>/secrets/vpn（须在 Docker 共享盘内）
#   CTF_VPN_SIDECAR_IMAGE   sidecar 镜像，缺省 ctftutor-vpn-sidecar:latest（scripts/build-vpn-sidecar.sh 构建）
# dev 栈不需要 CTF_VPN_SECRETS_HOST_DIR / CTF_VPN_DOCKER_NETWORK（那是 Docker 验收栈用的）。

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

# Resolve the Windows PID reported by MSYS before asking Windows to stop the
# owned process tree. Never fall back to killing an unrelated PID by number.
BACK_PID=""
FRONT_PID=""
cleanup_done=0
stop_pid() {
	[ -n "$1" ] || return 0
	local winpid
	winpid="$(ps -p "$1" 2>/dev/null | awk 'NR == 2 { print $4 }' | tr -d '[:space:]' || true)"
	case "$winpid" in
		''|*[!0-9]*) return 0 ;;
	esac
	taskkill //F //T //PID "$winpid" >/dev/null 2>&1 || true
}
cleanup() {
	[ "$cleanup_done" -eq 0 ] || return 0
	cleanup_done=1
	stop_pid "$BACK_PID"
	stop_pid "$FRONT_PID"
}
handle_signal() {
	local code="$1"
	trap - EXIT INT TERM
	cleanup
	exit "$code"
}
trap cleanup EXIT
trap 'handle_signal 130' INT
trap 'handle_signal 143' TERM

# All three ports must be free before starting either server. The listener query
# is read-only and reports owners; it never terminates processes.
for port in "$HTTP_PORT" "$PROXY_PORT" "$WEB_PORT"; do
	if ! listeners="$(powershell.exe -NoProfile -Command "\$ErrorActionPreference='Stop'; Get-NetTCPConnection -State Listen | Where-Object { \$_.LocalPort -eq $port } | Select-Object -ExpandProperty OwningProcess -Unique" | tr -d '\r')"; then
		echo "[dev] 无法检查端口 $port；不启动开发服务" >&2
		exit 1
	fi
	if [ -n "$listeners" ]; then
		echo "[dev] 端口 $port 已被占用，PID: $(printf '%s' "$listeners" | tr '\n' ' ')；不会终止占用者" >&2
		exit 1
	fi
done

# The development backend requires the project PostgreSQL instance; fail closed
# instead of letting a server process die while the other services keep running.
if ! docker inspect ctftutor-postgres >/dev/null 2>&1; then
	echo "[dev] 未找到 PostgreSQL 容器 ctftutor-postgres；不启动开发服务" >&2
	exit 1
fi
if [ "$(docker inspect -f '{{.State.Running}}' ctftutor-postgres)" != "true" ]; then
	echo "[dev] 启动 PostgreSQL 容器 ctftutor-postgres"
	docker start ctftutor-postgres >/dev/null
fi
pg_ready=0
for _ in $(seq 1 30); do
	if docker exec ctftutor-postgres pg_isready -U artex -d artex >/dev/null 2>&1; then
		pg_ready=1
		break
	fi
	sleep 1
done
if [ "$pg_ready" -ne 1 ]; then
	echo "[dev] PostgreSQL 容器未就绪；不启动开发服务" >&2
	exit 1
fi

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
		-build.entrypoint "./ctftutor-dev.exe" \
		-build.entrypoint "-addr" -build.entrypoint ":$HTTP_PORT" \
		-build.entrypoint "-proxy" -build.entrypoint "127.0.0.1:$PROXY_PORT" &
else
	BACK_HINT="未装 air，Go 改动需 Ctrl-C 重跑"
	go run ./cmd/ctftutor -addr ":$HTTP_PORT" -proxy "127.0.0.1:$PROXY_PORT" &
fi
BACK_PID=$!

( cd web && exec node node_modules/next/dist/bin/next dev --webpack -p "$WEB_PORT" ) &
FRONT_PID=$!

echo "[dev] 后端 http://127.0.0.1:$HTTP_PORT  代理 127.0.0.1:$PROXY_PORT（$BACK_HINT）"
echo "[dev] 前端 http://localhost:$WEB_PORT  webpack 模式，保存即热更新（Ctrl-C 退出）"
set +e
wait -n "$BACK_PID" "$FRONT_PID"
status=$?
set -e
if [ "$status" -eq 0 ]; then
	echo "[dev] 有进程正常退出，正在停止另一个…"
else
	echo "[dev] 子进程异常退出（状态 $status），正在停止另一个…" >&2
fi
exit "$status"

