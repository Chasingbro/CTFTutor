# 部署手册（本机 Docker）

> 状态型文档：记录当前脚本的操作方式，不维护活实例清单。全部命令从当前克隆的仓库根执行。
> 构建、部署、重启、停止和数据销毁均需单独授权；本手册不是执行授权。
>
> **端口提示**：本机若同时运行上游 ARTEX（8787/8788/5173），CTFTutor 的 compose 与服务脚本
> 使用 9787/9788/5174；容器内监听仍是 8787/8788。

## 本机热更新开发

在 Git Bash 中从仓库根运行 `./dev.sh`。需要本机 Go、Node、前端依赖及可用的 `ctftutor-postgres` 容器；数据库未就绪时脚本退出，不继续启动半套服务。

- 前端固定使用 Webpack dev，避免 Windows 上 Turbopack 的 CSS 子进程初始化失败；不影响静态导出的构建配置。
- 默认 HTTP / 流量代理 / 前端端口为 `9787` / `9788` / `5174`。可用 `CTF_DEV_HTTP_PORT`、`CTF_DEV_PROXY_PORT`、`CTF_DEV_WEB_PORT` 覆盖；三端口必须不同，禁止使用上游的 `8787` / `8788`。
- 启动前检查监听端口；冲突时打印端口和 PID，以非零状态退出，不终止占用者。先核实残留进程归属，再关闭旧开发终端重试。
- 安装 Air 时保留 Go 热重载；没有 Air 时退回 `go run`，Go 修改需手动重启。前端保存触发 HMR。
- `Ctrl-C` 或 TERM 只清理本次脚本持有的进程树；Git Bash PID 先解析成 Windows PID，避免误杀或残留。任一子进程退出时同时收尾另一侧并保留退出码。
- 启动后确认三个端口、单个后端进程及 `/api/health`；页面 200 不能代替登录后的功能验收。数据库测试的独立库和 skip 语义见 [architecture.md](architecture.md)，本脚本不改变测试语义。

## 镜像：自建，不拉上游

上游 `autumn27/artex` 镜像已不可拉取。本仓库用多阶段 `Dockerfile` 自建 `ctftutor:local`：
前端静态导出与 Go 编译都在镜像内完成，runtime 带全量 CTF 工具链
（nmap/tshark/gdb/sleuthkit/testdisk/rizin/wabt/Playwright+chromium/pwntools/Ghidra/jadx 等）。
设计与版本钉死见 [去上游计划书](plans/2026-11-16-de-upstream-self-hosted-image.md) §4。

## 前置条件

- Docker Desktop 与 Compose v2
- 充足空闲磁盘（全工具链镜像 + 构建缓存；实测体积回填计划书 §8.1）
- **不需要**本机装 Go 或 Node —— 都在镜像里编译
- 基础镜像预拉（本机 Docker Hub 直连会被重置，只有 `docker.1ms.run` 可用）：

```bash
for img in node:22-bookworm golang:1.26 python:3.12-slim-bookworm postgres:16-alpine; do
  docker pull "docker.1ms.run/library/$img" && docker tag "docker.1ms.run/library/$img" "$img"
done
```

- Ghidra/jadx 从 GitHub release 下载，构建期需注入代理（Docker Desktop 用 `host.docker.internal`）：

```bash
docker compose build \
  --build-arg HTTP_PROXY=http://host.docker.internal:7897 \
  --build-arg HTTPS_PROXY=http://host.docker.internal:7897
```

## 构建与启动

```bash
cp .env.example .env      # 按需改 POSTGRES_PASSWORD 与 LLM 配置
docker compose build      # 首次较久；基础镜像与代理见上
docker compose up -d
curl -fsS --noproxy '*' http://127.0.0.1:9787/api/health   # 期望 {"ok":true}
```

compose 服务名 `ctftutor`（+ `postgres`），`build.target: runtime`，`pull_policy: never`。
容器内端口 8787/8788，宿主映射 9787/9788。

## 启动后

访问 http://localhost:9787，首次进 `/setup` 设置管理员用户名与密码。
之后用 setup 时设置的用户名登录，不是固定用户名；已有账号沿用其实际用户名。

| 端口 | 用途 | 暴露范围 |
|---|---|---|
| 9787（宿主 → 容器 8787） | 前端 + API + SSE | 0.0.0.0 |
| 9788（宿主 → 容器 8788） | 流量录制代理 | 仅 127.0.0.1 |

## 日常运维

```bash
docker compose ps                    # 状态
docker compose logs -f ctftutor      # 后端日志
docker compose restart ctftutor      # 重启（DB 结构启动时自动幂等迁移）
docker compose down                  # 停止，保留数据卷
docker compose down -v               # 连 pgdata 一起删 —— 数据全丢
```

数据位置：命名卷 `ctftutor_pgdata`（Postgres）、[../data/](../data)（`jwt.key` 等）。

## 改代码后重新部署

```bash
docker compose build && docker compose up -d
```

工具层在前、二进制在后的分层顺序保证改代码只重跑末几层。
`docker compose up -d` 检测到镜像 ID 变化会自动重建容器。

## 一键脚本 `scripts/start.sh`

`scripts/start.sh` 把镜像构建、PG 启动、健康检查封装起来，用于**验收与演示**。
日常开发不用它，走 [../AGENTS.md](../AGENTS.md) 的 `./dev.sh`。

```bash
./scripts/start.sh                 # 确保镜像存在 + 前台启动，默认 http://127.0.0.1:9787
./scripts/start.sh -d              # 后台启动
./scripts/start.sh -d --port 9887  # 换 HTTP 端口（默认 9787 被占用时）
./scripts/start.sh --no-image      # 不建镜像：容器内编译 dist/ctftutor 挂载运行（快速迭代，无工具链）
./scripts/start.sh status          # 看容器状态与实际访问地址
./scripts/start.sh logs            # 跟随日志
./scripts/start.sh stop            # 停止，数据保留（再 start 即恢复）
./scripts/start.sh clean           # 销毁容器 + 数据库卷 + data/（会丢账号与题库）
./scripts/start.sh build-only      # 只构建（默认镜像；--no-image 时产 dist/ctftutor），不启动
```

首次启动后访问 `/setup` 设置管理员用户名与密码；之后 `/login` 用该账号登录。PG 默认映射到宿主机
`127.0.0.1:5433`（避开常被占用的 5432），数据在 docker 卷 `ctftutor-pgdata` 与 [../data](../data)。

**与 compose 栈不是同一套**：本脚本用容器 `ctftutor` + 卷 `ctftutor-pgdata`，compose 用
`ctftutor-ctftutor-1` + 卷 `ctftutor_pgdata`。两者会争抢 9787，本地联调前先
`docker compose stop ctftutor`。`--no-image` 底座是 `golang:1.26`，无 node/playwright/nmap，
browser MCP 与外部工具不可用，只适合改 Go 代码时快速重启。

## 排障

| 现象 | 原因 | 处理 |
|---|---|---|
| 基础镜像拉取认证失败 / 连接重置 | Docker Hub 直连被重置 | 按「前置条件」经 `docker.1ms.run` 预拉并重 tag |
| `resolve image config for docker-image://docker/dockerfile:1` TLS 失败 | 构建期元数据解析偶发走 IPv6 | 先 `docker pull docker.1ms.run/library/dockerfile:1` 重 tag，或带 `--pull=false` 重跑 |
| Ghidra/jadx 下载失败 | GitHub 资产需代理 | 构建时注入 `HTTP_PROXY`/`HTTPS_PROXY`（`host.docker.internal:7897`） |
| apt 报 `Unable to locate package upx/rizin` | bookworm main/contrib 均无此二包 | Dockerfile 已改走 GitHub release 静态包（7b 层）；自建层勿改回 apt |
| GitHub 大文件下载中途 `curl: (92) HTTP/2 stream ... PROTOCOL_ERROR` | 代理长连接不稳，HTTP/2 流被掐断 | Dockerfile 的 GitHub 下载已加 `--http1.1 -C - --retry-all-errors`（断点续传 + 全错误重试）；仍失败就重跑 build，缓存层不丢 |
| `playwright install` 报 `Client network socket disconnected` | 浏览器二进制大文件易被中断 | Dockerfile 已走 npmmirror + `PLAYWRIGHT_DOWNLOAD_CONNECTION_TIMEOUT=180000` + 5 次重试；仍失败则重跑 |
| tshark 安装卡住 | wireshark-common debconf 提问 | Dockerfile 已预置 `debconf-set-selections`；自建层勿删 |
| 页面空白、无前端 | 构建漏了 `-tags embedui` | compose 构建已带；手工编译时确认该 tag |
| 后端日志 `no LLM provider configured` | 未配置 LLM | 填 `.env` 密钥或走 UI「系统 → LLM」 |

## 改动记录

- 2026-11-18 P0 自建镜像落地：compose 改 `build:` + 服务名 `ctftutor`，删 override/bench/install.sh/update.sh，`scripts/start.sh` 默认走 `ctftutor:local`（`--no-image` 保留挂载路径），本手册同步重写。
- 2026-11-16 从 `AGENTS.md` 下沉「一键脚本 start.sh」小节（含与 compose 栈的容器/卷/端口差异警告）。
- 2026-11-08 首次建立：基于源码完成本机 Docker 部署，记录上述步骤与排障项。