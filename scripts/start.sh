#!/usr/bin/env bash
#
# CTFTutor 一键启动脚本（Windows Git Bash / Linux / macOS 通用）
#
# 默认走自建精简镜像 ctf-toolbox-slim:local（Dockerfile 多阶段构建，
# Web/Pwn + Playwright + Python CTF + rizin/upx）。完整取证/逆向镜像为
# ctf-toolbox:local，可用 CTF_IMAGE_VARIANT=ctf-toolbox 切换。镜像不存在时自动 build。
#
# --no-image：快速迭代路径。不建镜像，用 golang:1.26 作底座，宿主机容器内
# 编译 dist/ctftutor 后挂载进容器（该底座无 node/playwright/nmap，browser MCP
# 与外部工具不可用，只适合改 Go 代码时快速重启）。
#
# 用法：
#   ./scripts/start.sh                 构建镜像并前台启动（Ctrl-C 停止）
#   ./scripts/start.sh -d              后台启动
#   ./scripts/start.sh -d --port 9000  换 HTTP 端口
#   ./scripts/start.sh --no-image      不建镜像，挂载预编译二进制（快速迭代）
#   ./scripts/start.sh build-only      只构建（镜像或二进制），不启动
#   ./scripts/start.sh status          查看容器与访问地址
#   ./scripts/start.sh logs            跟随服务日志
#   ./scripts/start.sh stop            停止（保留数据）
#   ./scripts/start.sh clean           停止并删除数据卷（销毁题库与账号）
#
# 环境变量：
#   CTF_HTTP_PORT     HTTP 端口，默认 9787
#   CTF_PG_PORT       PG 映射到宿主机的端口，默认 5433
#   CTF_DATA_DIR      数据目录，默认 <仓库>/data
#   CTF_PG_PASSWORD   数据库密码，默认 ctftutor（仅本地开发用）
#   CTF_NETWORK       docker 网络名，默认 ctftutor-net
#   CTF_APP_IMAGE     自建镜像名，默认 <CTF_IMAGE_VARIANT>:local
#   CTF_IMAGE_VARIANT 镜像 target：ctf-toolbox-slim（默认）或 ctf-toolbox（完整）
#   CTF_PULL=1        --no-image 模式下启动前拉取基础镜像
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

APP=ctftutor
PG=ctftutor-postgres
NET="${CTF_NETWORK:-ctftutor-net}"
HTTP_PORT="${CTF_HTTP_PORT:-9787}"
PG_PORT="${CTF_PG_PORT:-5433}"
DATA_DIR="${CTF_DATA_DIR:-$ROOT/data}"
IMAGE_VARIANT="${CTF_IMAGE_VARIANT:-}"
APP_IMAGE="${CTF_APP_IMAGE:-}"
if [ -z "$APP_IMAGE" ]; then
	IMAGE_VARIANT="${IMAGE_VARIANT:-ctf-toolbox-slim}"
	APP_IMAGE="$IMAGE_VARIANT:local"
elif [ -z "$IMAGE_VARIANT" ]; then
	case "$APP_IMAGE" in
		ctf-toolbox:*) IMAGE_VARIANT=ctf-toolbox ;;
		*) IMAGE_VARIANT=ctf-toolbox-slim ;;
	esac
fi
case "$IMAGE_VARIANT" in
	ctf-toolbox-slim|ctf-toolbox) ;;
	*) printf '无效 CTF_IMAGE_VARIANT=%s（只允许 ctf-toolbox-slim / ctf-toolbox）\n' "$IMAGE_VARIANT" >&2; exit 1 ;;
esac
export CTF_IMAGE_VARIANT="$IMAGE_VARIANT"
export CTF_APP_IMAGE="$APP_IMAGE"
GO_IMAGE="${CTF_GO_IMAGE:-golang:1.26}"
NODE_IMAGE="${CTF_NODE_IMAGE:-node:22-bookworm}"
PG_IMAGE="${CTF_PG_IMAGE:-postgres:16-alpine}"
PG_USER=artex
PG_PASS="${CTF_PG_PASSWORD:-ctftutor}"
PG_DB=artex
NO_IMAGE=0

# Git Bash(MSYS) 会把 /src、-w /app 这类参数当 Windows 路径改写，docker 于是收到
# C:/Users/.../git/src。整份脚本内禁用该转换。
export MSYS_NO_PATHCONV=1
export MSYS2_ARG_CONV_EXCL='*'

c_info() { printf '\033[36m[*]\033[0m %s\n' "$*"; }
c_ok()   { printf '\033[32m[+]\033[0m %s\n' "$*"; }
c_warn() { printf '\033[33m[!]\033[0m %s\n' "$*" >&2; }
c_die()  { printf '\033[31m[x]\033[0m %s\n' "$*" >&2; exit 1; }

need_docker() {
	command -v docker >/dev/null 2>&1 || c_die "未检测到 docker，请先安装 Docker Desktop。"
	docker info >/dev/null 2>&1 || c_die "Docker 未运行，请先启动 Docker Desktop。"
}

# 端口占用检查：既要看容器映射（docker ps），也要看宿主机监听（netstat）。
# 只查 docker 会漏掉「宿主上另一个程序占了这个端口」的情况。
port_free() {
	local p="$1"
	docker ps --format '{{.Ports}}' 2>/dev/null | grep -qE "[:.]$p->" && return 1
	if command -v netstat >/dev/null 2>&1; then
		netstat -ano 2>/dev/null | grep -qE "[[:space:]:]$p[[:space:]].*LISTENING" && return 1
	fi
	return 0
}

ensure_network() {
	docker network inspect "$NET" >/dev/null 2>&1 || docker network create "$NET" >/dev/null
}

# --no-image 路径：前端静态资源 + Go 单二进制。产物留在宿主机 dist/，运行容器
# 直接挂载，所以改代码后重跑本脚本即可，不必重建镜像。
build_binary() {
	c_info "构建前端静态资源（Next.js 静态导出）"
	docker run --rm \
		-v "$ROOT:/src" -w /src/web \
		-v "ctftutor-node-modules:/src/web/node_modules" \
		"$NODE_IMAGE" \
		sh -c 'if [ ! -d node_modules/next ]; then npm ci --no-audit --no-fund; fi && NEXT_EXPORT=1 npx next build'
	[ -d web/out ] || c_die "前端构建失败：web/out 不存在"

	c_info "同步前端到 server/webui/dist（go:embed 的入口；_next/ 依赖 go:embed all:）"
	rm -rf server/webui/dist
	cp -R web/out server/webui/dist

	c_info "编译单二进制（-tags embedui）"
	mkdir -p dist
	docker run --rm \
		-v "$ROOT:/src" -w /src \
		-v "ctftutor-gomod:/go/pkg/mod" \
		-v "ctftutor-gocache:/root/.cache/go-build" \
		-e CGO_ENABLED=0 \
		"$GO_IMAGE" \
		go build -tags embedui -trimpath -ldflags "-s -w" -o dist/ctftutor ./cmd/ctftutor
	[ -f dist/ctftutor ] || c_die "构建失败：dist/ctftutor 不存在"
	c_ok "构建完成：dist/ctftutor（$(du -h dist/ctftutor | cut -f1)）"
}

# 自建镜像：不存在就构建。基础镜像需先经 docker.1ms.run 预拉重 tag（见 Dockerfile 头部）。
ensure_app_image() {
	if docker image inspect "$APP_IMAGE" >/dev/null 2>&1; then
		return 0
	fi
	c_info "镜像 $APP_IMAGE 不存在，开始构建（首次较久）"
	docker compose build || c_die "镜像构建失败。基础镜像是否已预拉？见 Dockerfile 头部说明。"
}

start_pg() {
	if docker ps -a --format '{{.Names}}' | grep -qx "$PG"; then
		if [ "$(docker inspect -f '{{.State.Running}}' "$PG")" != "true" ]; then
			c_info "启动已有数据库容器 $PG"
			docker start "$PG" >/dev/null
		fi
	else
		port_free "$PG_PORT" || c_die "端口 $PG_PORT 已被占用，请用 CTF_PG_PORT=其它端口 重试。"
		c_info "创建数据库容器 $PG（宿主端口 $PG_PORT）"
		docker run -d --name "$PG" --network "$NET" \
			-e POSTGRES_USER="$PG_USER" -e POSTGRES_PASSWORD="$PG_PASS" -e POSTGRES_DB="$PG_DB" \
			-p "127.0.0.1:$PG_PORT:5432" \
			-v "ctftutor-pgdata:/var/lib/postgresql/data" \
			"$PG_IMAGE" >/dev/null
	fi

	c_info "等待数据库接受连接…"
	for _ in $(seq 1 60); do
		if docker exec "$PG" pg_isready -U "$PG_USER" -d "$PG_DB" >/dev/null 2>&1; then
			c_ok "数据库就绪"
			return 0
		fi
		sleep 1
	done
	c_die "数据库 60 秒内未就绪，查看：docker logs $PG"
}

# 用仓库自带的 start.sh 作入口：它负责把 SIGTERM 转发给 ctftutor（否则 docker stop
# 只能等 10 秒后 SIGKILL 硬杀）并在进程崩溃后退避重启。直接跑二进制两者都会失效。
start_app() {
	mkdir -p "$DATA_DIR"
	local want_image="$APP_IMAGE"
	[ "$NO_IMAGE" = "1" ] && want_image="$GO_IMAGE"

	# 已有容器且底座一致就重启它；底座变了（镜像模式 <-> --no-image）才重建。
	# 数据在绑定挂载与 pg 卷里，重建容器不丢数据。
	if docker ps -a --format '{{.Names}}' | grep -qx "$APP"; then
		local cur_image
		cur_image="$(docker inspect -f '{{.Config.Image}}' "$APP" 2>/dev/null || true)"
		if [ "$cur_image" = "$want_image" ]; then
			c_info "重启已有服务容器 $APP"
			docker start "$APP" >/dev/null
		else
			c_info "容器底座变化（$cur_image -> $want_image），重建容器（数据保留）"
			docker rm -f "$APP" >/dev/null
		fi
	fi

	if ! docker ps -a --format '{{.Names}}' | grep -qx "$APP"; then
		port_free "$HTTP_PORT" || c_die "端口 $HTTP_PORT 已被占用（可能是另一个 CTFTutor 部署），请用 --port 换端口。"
		c_info "启动服务容器 $APP（宿主端口 $HTTP_PORT，底座 $want_image）"
		# VPN sidecar 接线（docker-out-of-docker）：app 容器内经宿主 daemon 拉起 sidecar。
		# - docker.sock：让容器内后端能操作宿主 docker。
		# - secrets：宿主目录挂到容器内 /app/vpn-secrets（后端写配置处）；sidecar 的 -v 源
		#   由 daemon 在宿主解释，故另传宿主路径 CTF_VPN_SECRETS_HOST_DIR（两者指向同一文件）。
		# - 网络模式：sidecar 加入 $NET，后端经容器 IP:1080 注入（容器内 127.0.0.1 是自身，
		#   够不到宿主回环发布的端口）；SOCKS 仍只在隔离桥内可达，不暴露到宿主外部。
		# - docker CLI：golang 底座不带，需 scripts/fetch-docker-cli.sh provisioning 到
		#   dist/docker-cli/docker；缺失只警告，不阻断非 VPN 使用（dev 栈不受影响）。
		mkdir -p "$ROOT/secrets/vpn"
		local vpn_args=(
			-v "/var/run/docker.sock:/var/run/docker.sock"
			-v "$ROOT/secrets/vpn:/app/vpn-secrets"
			-e "CTF_VPN_SECRETS_DIR=/app/vpn-secrets"
			-e "CTF_VPN_SECRETS_HOST_DIR=$ROOT/secrets/vpn"
			-e "CTF_VPN_DOCKER_NETWORK=$NET"
			-e "CTF_VPN_SIDECAR_IMAGE=${CTF_VPN_SIDECAR_IMAGE:-ctftutor-vpn-sidecar:latest}"
		)
		if [ -f "$ROOT/dist/docker-cli/docker" ]; then
			vpn_args+=(-v "$ROOT/dist/docker-cli/docker:/usr/local/bin/docker:ro")
		else
			c_warn "缺 Linux docker CLI（dist/docker-cli/docker）：Docker 栈内 VPN 启停不可用，运行 scripts/fetch-docker-cli.sh 补齐；dev 栈与其余功能不受影响。"
		fi
		# -proxy 传空串：容器内不额外监听流量录制代理端口。需要录制 web 题流量时，
		# 改成 -proxy 0.0.0.0:8788 并额外 -p 127.0.0.1:9788:8788。
		if [ "$NO_IMAGE" = "1" ]; then
			docker run -d --name "$APP" --network "$NET" \
				-p "$HTTP_PORT:8787" \
				-v "$ROOT/dist/ctftutor:/app/ctftutor:ro" \
				-v "$ROOT/start.sh:/app/start.sh:ro" \
				-v "$DATA_DIR:/app/data" \
				-v "$ROOT/skills:/app/skills:ro" \
				"${vpn_args[@]}" \
				-w /app \
				-e CTF_PG_DSN="postgres://$PG_USER:$PG_PASS@$PG:5432/$PG_DB?sslmode=disable" \
				--entrypoint sh "$GO_IMAGE" \
				-c 'chmod +x /app/start.sh 2>/dev/null; cd /app && exec ./start.sh -addr :8787 -data /app/data -proxy ""' >/dev/null
		else
			docker run -d --name "$APP" --network "$NET" \
				-p "$HTTP_PORT:8787" \
				-v "$DATA_DIR:/app/data" \
				-v "$ROOT/skills:/app/skills:ro" \
				"${vpn_args[@]}" \
				-e CTF_PG_DSN="postgres://$PG_USER:$PG_PASS@$PG:5432/$PG_DB?sslmode=disable" \
				-e "CTF_TOOL_IMAGE=$APP_IMAGE" \
				"$APP_IMAGE" \
				-addr :8787 -data /app/data -proxy "" >/dev/null
		fi
	fi

	c_info "等待服务就绪…"
	for _ in $(seq 1 90); do
		# 从宿主机探活：容器底座不一定带 curl，宿主机 curl 一定在。
		if command -v curl >/dev/null 2>&1; then
			curl -fsS --noproxy '*' "http://127.0.0.1:$HTTP_PORT/api/health" 2>/dev/null | grep -q '"ok":true' && { c_ok "服务已就绪"; return 0; }
		else
			docker exec "$APP" sh -c "wget -qO- http://127.0.0.1:8787/api/health 2>/dev/null || true" | grep -q '"ok":true' && { c_ok "服务已就绪"; return 0; }
		fi
		sleep 1
	done
	c_warn "健康检查未通过，请查看：docker logs $APP"
}

usage() {
	cat <<'EOF'
CTFTutor 启动脚本

  ./scripts/start.sh                 构建镜像并前台启动
  ./scripts/start.sh -d              后台启动
  ./scripts/start.sh -d --port 9887  指定 HTTP 端口
  ./scripts/start.sh --no-image      不建镜像，挂载预编译二进制（快速迭代）
  ./scripts/start.sh build-only      只构建，不启动
  ./scripts/start.sh status          查看容器与访问地址
  ./scripts/start.sh logs            跟随服务日志
  ./scripts/start.sh stop            停止（保留数据）
  ./scripts/start.sh clean           停止并删除数据卷（销毁题库与账号）

环境变量：
  CTF_HTTP_PORT   默认 9787
  CTF_PG_PORT     默认 5433
  CTF_DATA_DIR    默认 ./data
  CTF_IMAGE_VARIANT 默认 ctf-toolbox-slim；完整版用 ctf-toolbox
  CTF_APP_IMAGE   默认 <CTF_IMAGE_VARIANT>:local
  CTF_PULL=1      --no-image 模式下启动前拉取基础镜像
EOF
}

DETACH=0
CMD=start
while [ $# -gt 0 ]; do
	case "$1" in
		-d|--detach) DETACH=1; shift ;;
		--port)    [ $# -ge 2 ] || c_die "--port 需要参数";    HTTP_PORT="$2"; shift 2 ;;
		--pg-port) [ $# -ge 2 ] || c_die "--pg-port 需要参数"; PG_PORT="$2";   shift 2 ;;
		--no-image) NO_IMAGE=1; shift ;;
		build-only|status|logs|stop|clean) CMD="$1"; shift ;;
		-h|--help) usage; exit 0 ;;
		*) c_die "未知参数：$1（--help 查看用法）" ;;
	esac
done

need_docker

case "$CMD" in
	stop)
		# 只停不删：保留容器以便 docker start 快速恢复，也让 status/logs 仍能看到它。
		# 要真正销毁用 clean。
		docker stop "$APP" >/dev/null 2>&1 || true
		docker stop "$PG"  >/dev/null 2>&1 || true
		c_ok "已停止；数据保留在卷 ctftutor-pgdata 与 $DATA_DIR（恢复：./scripts/start.sh -d 或 docker start）"
		;;
	clean)
		docker rm -f "$APP" >/dev/null 2>&1 || true
		docker rm -f "$PG"  >/dev/null 2>&1 || true
		docker volume rm ctftutor-pgdata >/dev/null 2>&1 || true
		rm -rf "$DATA_DIR"
		c_ok "已清空：容器、数据库卷、$DATA_DIR 全部删除"
		;;
	logs)
		docker logs -f "$APP"
		;;
	status)
		docker ps -a --filter "name=ctftutor" --format 'table {{.Names}}\t{{.Status}}\t{{.Ports}}'
		# 端口以容器实际映射为准：后台启动后再执行 status，脚本变量早已回落默认值。
		real="$(docker port "$APP" 8787/tcp 2>/dev/null | head -1 | sed 's/.*://')"
		[ -n "$real" ] || real="$HTTP_PORT"
		printf '\n访问：http://127.0.0.1:%s\n' "$real"
		;;
	*)
		if [ "$NO_IMAGE" = "1" ]; then
			if [ "${CTF_PULL:-0}" = "1" ]; then
				c_info "拉取基础镜像"
				docker pull "$GO_IMAGE"; docker pull "$NODE_IMAGE"; docker pull "$PG_IMAGE"
			fi
			ensure_network
			build_binary
			if [ "$CMD" = "build-only" ]; then
				c_ok "仅构建完成：dist/ctftutor"
				exit 0
			fi
		else
			ensure_network
			ensure_app_image
			if [ "$CMD" = "build-only" ]; then
				c_ok "仅构建完成：镜像 $APP_IMAGE"
				exit 0
			fi
		fi
		start_pg
		start_app
		if [ "$DETACH" = "1" ]; then
			c_ok "已在后台启动：http://127.0.0.1:$HTTP_PORT"
			echo "    首次访问请在 /setup 设置管理员密码"
			echo "    停止：./scripts/start.sh stop    日志：./scripts/start.sh logs"
		else
			c_ok "前台运行中：http://127.0.0.1:$HTTP_PORT  （Ctrl-C 停止）"
			trap 'docker rm -f "$APP" >/dev/null 2>&1 || true; docker stop "$PG" >/dev/null 2>&1 || true; echo; c_ok "已停止"' INT TERM
			docker logs -f "$APP"
		fi
		;;
esac
