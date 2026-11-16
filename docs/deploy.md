# 部署手册（本机 Docker）

> 状态型文档：记录"怎么部署"。部署现状（容器、版本、端口占用）以
> [../.context/PROJECT_STATE.md](../.context/PROJECT_STATE.md) 为准。
>
> **端口提示**：本机若同时运行上游 ARTEX（8787/8788/5173），CTFTutor 的 compose 与服务脚本
> 使用 9787/9788/5174；容器内监听仍是 8787/8788。

## 为什么不用官方镜像

README 顶部已说明：本仓库是最后一个版本的纯源码备份，**Docker 部署源已失效**。
`docker-compose.yml` 里写的 `autumn27/artex:latest` 拉不到，必须本地构建后覆盖镜像引用。

## 前置条件

- Docker Desktop 与 Compose v2
- 约 5GB 空闲磁盘（镜像 2.4GB + 构建缓存）
- **不需要**本机装 Go 或 Node —— 都在容器里编译

## 构建与启动

### 1. 前端静态导出

```bash
cd /d/_Project/ARTEX

docker run --rm \
  -v "D:/_Project/ARTEX:/src" \
  -v "artex-web-nm:/src/web/node_modules" \
  -w /src/web node:22-bookworm \
  bash -lc "npm ci --no-audit --no-fund && NEXT_EXPORT=1 npm run build:static"
```

`node_modules` 挂命名卷而非宿主机目录：Windows 绑定挂载上装几万个依赖小文件会慢十倍以上。

### 2. 同步并编译 Go 二进制

```bash
mkdir -p server/webui/dist && cp -r web/out/. server/webui/dist/

docker run --rm \
  -v "D:/_Project/ARTEX:/src" \
  -v "artex-gomod:/go/pkg/mod" \
  -v "artex-gocache:/root/.cache/go-build" \
  -w /src \
  -e CGO_ENABLED=0 -e GOOS=linux -e GOARCH=amd64 \
  golang:1.26 \
  /usr/local/go/bin/go build -tags embedui -trimpath \
    -ldflags "-s -w -buildid= -X main.version=0.3.3-local" \
    -o dist/amd64/artex ./cmd/artex
```

两个必须遵守的点：

- **用 `/usr/local/go/bin/go` 绝对路径**。`bash -lc` 会重置 PATH，直接写 `go` 会 `command not found`。
- **`-tags embedui` 不能漏**。否则 `server/webui_stub.go` 生效，二进制里没有前端。

### 3. 构建运行镜像

```bash
docker build --platform linux/amd64 -t artex:local .
```

`dist/amd64/artex` 必须已存在 —— Dockerfile 会 `COPY dist/${TARGETARCH}/artex`。

### 4. 配置与启动

```bash
cp .env.example .env      # 填 POSTGRES_PASSWORD
docker compose up -d
```

需要 [../docker-compose.override.yml](../docker-compose.override.yml) 把服务指向本地镜像：

```yaml
services:
  artex:
    image: artex:local
    pull_policy: never
```

compose 会自动叠加该文件，不需要 `-f`。**没有它会去拉失效的官方镜像并失败。**

## 启动后

访问 http://localhost:9787，首次进 `/setup` 设管理员密码。
登录用户名固定是 `ARTEX`（硬编码于 `server/auth.go:275`），不是邮箱。

| 端口 | 用途 | 暴露范围 |
|---|---|---|
| 9787（宿主 → 容器 8787） | 前端 + API + SSE | 0.0.0.0 |
| 9788（宿主 → 容器 8788） | 流量录制代理 | 仅 127.0.0.1 |

## 日常运维

```bash
docker compose ps                    # 状态
docker compose logs -f artex         # 后端日志
docker compose restart artex         # 重启（DB 结构启动时自动幂等迁移）
docker compose down                  # 停止，保留数据卷
docker compose down -v               # 连 pgdata 一起删 —— 数据全丢
```

数据位置：命名卷 `artex_pgdata`（Postgres）、[../data/](../data)（`jwt.key` 等）。

## 改代码后重新部署

重跑步骤 1–2（或只跑改动的那一端），然后：

```bash
docker build --platform linux/amd64 -t artex:local . && docker compose up -d
```

`docker compose up -d` 检测到镜像 ID 变化会自动重建容器。

## 一键脚本 `scripts/start.sh`

上面的 compose 流程是手工分步版；`scripts/start.sh` 把前端导出、Go 编译、PG 启动、健康检查
封装在容器里，用于**验收与演示**。日常开发不用它，走 [../AGENTS.md](../AGENTS.md) 的 `./dev.sh`。

```bash
./scripts/start.sh                 # 构建 + 前台启动，默认 http://127.0.0.1:9787
./scripts/start.sh -d              # 后台启动
./scripts/start.sh -d --port 9887  # 换 HTTP 端口（默认 9787 被占用时）
./scripts/start.sh status          # 看容器状态与实际访问地址
./scripts/start.sh logs            # 跟随日志
./scripts/start.sh stop            # 停止，数据保留（再 start 即恢复）
./scripts/start.sh clean           # 销毁容器 + 数据库卷 + data/（会丢账号与题库）
./scripts/start.sh build-only      # 只产出 dist/artex，不启动
```

首次启动后访问 `/setup` 设置管理员用户名与密码；之后 `/login` 用该账号登录。PG 默认映射到宿主机
`127.0.0.1:5433`（避开常被占用的 5432），数据在 docker 卷 `ctftutor-pgdata` 与 [../data](../data)。

**与 compose 栈不是同一套**：本脚本用容器 `ctftutor` + 卷 `ctftutor-pgdata`，上面的 compose 用
`artex-artex-1` + 卷 `artex_pgdata`。两者会争抢 8787/9787，本地联调前先
`docker compose stop artex`（或确认 compose 镜像内的 `dist/amd64/artex` 已用当前代码重建）。

## 排障

| 现象 | 原因 | 处理 |
|---|---|---|
| `resolve image config for docker-image://docker/dockerfile:1` TLS 失败 | 构建期元数据解析偶发走 IPv6 | 先 `docker pull docker/dockerfile:1`，再带 `--pull=false` 重跑 |
| `FROM python:3.12-slim-bookworm` 认证失败 | 同上 | 先 `docker pull python:3.12-slim-bookworm` |
| `playwright install` 报 `Client network socket disconnected` | 浏览器二进制走境外 CDN，大文件易被中断 | Dockerfile 已加 `PLAYWRIGHT_DOWNLOAD_CONNECTION_TIMEOUT=180000` + 5 次重试；仍失败则在能访问 CDN 的网络重跑 |
| 二进制编译报 `go: command not found` | `bash -lc` 重置了 PATH | 用 `/usr/local/go/bin/go` |
| 页面空白、无前端 | 构建漏了 `-tags embedui` | 重新编译，确认 `dist/amd64/artex` 约 39MB（内嵌前端后） |
| 后端日志 `no LLM provider configured` | 未配置 LLM | 填 `.env` 密钥或走 UI「系统 → LLM」 |

## 改动记录

- 2026-11-16 从 `AGENTS.md` 下沉「一键脚本 start.sh」小节（含与 compose 栈的容器/卷/端口差异警告）。
- 2026-11-08 首次建立：基于源码完成本机 Docker 部署，记录上述步骤与排障项。
