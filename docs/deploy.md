# 部署手册（本机 Docker）

> 状态型文档：记录当前脚本的操作方式，不维护活实例清单。全部命令从当前克隆的仓库根执行。
> 构建、部署、重启、停止和数据销毁均需单独授权；本手册不是执行授权。
> [去上游计划](plans/2026-11-16-de-upstream-self-hosted-image.md) 尚未反映为当前 compose/镜像实现，不能把计划当已部署事实。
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
# 在当前克隆的仓库根执行；Git Bash 转换为 Docker 可识别的宿主路径
repo_root="$(pwd -W)"

docker run --rm \
  -v "${repo_root}:/src" \
  -v "artex-web-nm:/src/web/node_modules" \
  -w /src/web node:22-bookworm \
  bash -lc "npm ci --no-audit --no-fund && NEXT_EXPORT=1 npm run build:static"
```

`node_modules` 挂命名卷而非宿主机目录：Windows 绑定挂载上装几万个依赖小文件会慢十倍以上。

### 2. 同步并编译 Go 二进制

```bash
mkdir -p server/webui/dist && cp -r web/out/. server/webui/dist/

docker run --rm \
  -v "${repo_root}:/src" \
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

访问 http://localhost:9787，首次进 `/setup` 设置管理员用户名与密码。
之后用 setup 时设置的用户名登录，不是固定用户名；已有账号沿用其实际用户名。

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

## VPN sidecar 接线与验收

平台账号可绑定一条 VPN 连接（`vpn_connections`），后端经该连接的出口访问平台：
WireGuard/OpenVPN 走独立 netns 的 sidecar 容器（SOCKS5），专有客户端走宿主兜底
（`kind='host'`，见下文）。sidecar 由 `server/vpn.go` 的 supervisor 经 docker 拉起；`server/vpn_lifecycle.go` 的后台循环做
refcount 派生、自动启停、健康判定与退避重连（事件进 `platform_runs`）。**VPN 只是路径，
不是许可**：ScopeGuard 三道闸门一律不变，双层白名单与路由防污染的设计理由见
[plans/2026-11-18-platform-vpn-gateway.md](plans/2026-11-18-platform-vpn-gateway.md) §4。

### 构建 sidecar 镜像

```bash
bash scripts/build-vpn-sidecar.sh        # 产出 ctftutor-vpn-sidecar:latest
```

### 两套栈的接线差异

| 项 | dev 栈（`./dev.sh`，后端跑宿主） | Docker 验收栈（`scripts/start.sh`，后端跑容器） |
|---|---|---|
| 谁拉起 sidecar | 宿主 docker | app 容器内经 `/var/run/docker.sock` 操作宿主 docker |
| SOCKS 可达方式 | 仅发布宿主回环 `127.0.0.1:<port>` | sidecar 加入 `ctftutor-net`，后端经容器 IP:1080（容器内 127.0.0.1 是自身，够不到宿主回环） |
| 配置目录 | `<keyDir>/secrets/vpn`（须在 Docker 共享盘内） | 宿主 `secrets/vpn` 挂到容器内 `/app/vpn-secrets`；sidecar 挂载源另传宿主路径 |
| docker CLI | 宿主自带 | golang 底座不带，需 `bash scripts/fetch-docker-cli.sh` 补齐到 `dist/docker-cli/docker` |

supervisor 读取的环境变量（缺省值见 `server/vpn.go`）：

| 变量 | 作用 | dev 栈 | Docker 栈（start.sh 自动设置） |
|---|---|---|---|
| `ARTEX_VPN_SECRETS_DIR` | 后端读写配置的目录 | 缺省 `<keyDir>/secrets/vpn` | `/app/vpn-secrets` |
| `ARTEX_VPN_SECRETS_HOST_DIR` | sidecar `-v` 的宿主侧源前缀（daemon 解释） | 留空（与上一致） | 宿主 `secrets/vpn` 路径 |
| `ARTEX_VPN_DOCKER_NETWORK` | 非空=容器栈：sidecar 加入该网络、用容器 IP | 留空 | `ctftutor-net` |
| `ARTEX_VPN_SIDECAR_IMAGE` | sidecar 镜像名 | 缺省 `ctftutor-vpn-sidecar:latest` | 同左 |
| `ARTEX_VPN_IDLE_SECONDS` | refcount=0 持续多久自动 stop | 缺省 600（10min） | 同左 |

Docker 栈缺 docker CLI 时只警告、不阻断非 VPN 功能；dev 栈不需要 fetch 脚本。

### 本机靶场验收（不触真实平台/第三方资产）

```bash
bash scripts/vpn-lab.sh
```

自建 wg server + 靶机容器（测试网段 `10.99.0.0/24`，临时密钥用后即删），五条证据须全 PASS：
出口源 IP ∈ 登记网段、AllowedIPs 被强制覆盖为登记网段（用户写 `0.0.0.0/0` 也被改）、
未登记网段被出口围栏拒绝、wg 握手建立、**宿主默认路由前后不变**。
靶场用的 docker 调用与 supervisor `Start` 逐参数一致，故同时覆盖 sidecar 与 supervisor 路径。

生命周期与 OpenVPN 另有门控集成演练（默认 skip，需 docker + 独立测试库）：

```bash
ARTEX_VPN_LAB=1 ARTEX_PG_DSN='...dbname=artex_test_xxx...' \
  go test ./server/ -run 'TestVPNLifecycleLab|TestVPNOpenVPNLab' -count=1 -v
```

- `TestVPNLifecycleLab`：容器死亡→同 tick 自动重连 running、refcount>0 自动 start、
  idle 回收 stop，三路径均核对 `platform_runs` 事件与重连后出口源 IP。
- `TestVPNOpenVPNLab`：static-key 靶场证明 tun0 出口源 IP ∈ 登记网段、`route-nopull` +
  配置剥离后路由只装登记网段（埋入的 `redirect-gateway`/无关 `route` 被剥）、围栏负例。

### supervisor + 平台 API 走 VPN（收工体验步骤）

起 dev 栈（端口段可照抄；DSN 换成自己的库，口令不写进文档）：

```bash
# postgres 容器若休眠后停了先恢复：docker start ctftutor-postgres
CTF_DEV_HTTP_PORT=9817 CTF_DEV_PROXY_PORT=9818 CTF_DEV_WEB_PORT=5196 \
  ARTEX_PG_DSN='host=127.0.0.1 port=5433 user=artex dbname=<你的库> sslmode=disable password=<口令>' \
  ./dev.sh
```

owner 登录后：

1. `POST /api/platform/accounts` 建平台账号（凭据按 §6 治理，正文不回显）。
2. `POST /api/platform/vpn/connections` 建连接：`account_id`、`kind=wireguard|openvpn`、
   `allowed_cidrs=["10.99.0.0/24"]`、`config`（配置正文，服务端写入 `secrets/vpn/<id>/wg0.conf`
   或 `client.ovpn`，0600；OpenVPN 另需同目录 `static.key`/证书文件由用户自行放置）。
3. `POST /api/platform/vpn/connections/<id>/start` → supervisor 裁决（网段重叠/白名单/配置可读）→ 拉 sidecar → 置 `running`。
4. 把平台 base 指向**仅隧道可达**的靶场平台，`GET .../practice/<g>/challenges` 与 pull/preview 应成功；
   靶机侧访问日志源 IP ∈ wg 网段。`stop` 后同请求应 fail-closed 报错（绝不静默直连）。
5. 合规负例：未登记 host 经探针 → 拒绝；空 `task_scope` → 只放行回环（闸门不动）。

```bash
go test ./platform/... ./probe/ ./server/   # ARTEX_PG_DSN 指向独立测试库（库名含 test）
node scripts/check-docs.mjs
```

### 宿主兜底（kind='host'）：专有客户端登记与验证

**目的**：平台专有 VPN 客户端只能宿主级运行（无法容器化）时，用 `kind='host'` 登记它承载的
网段。后端只做登记、可达性探针与状态读取，不控制客户端启停、不逆向协议、不自动安装。
激活期间独占：禁止其他 VPN 连接同时活跃（反向亦然）。

**操作**：

1. 手动启动专有客户端，确认 split-tunnel（只路由赛事网段）。客户端强制全局路由时，
   登记必须带 `split_tunnel=false` + `confirm_global_route=true` 显式确认，否则 422。
2. `POST /api/platform/vpn/connections`：`kind=host`、`allowed_cidrs=["<客户端分配网段>"]`、
   `probe_target="<网段内 IP:port>"`（如平台网关地址）；**不传 config**（host 无服务端配置）。
3. `POST .../start` → 可达性探针通过 → `running`。流量经宿主路由承载（平台客户端直连
   即走客户端隧道），无 SOCKS 出口、无 sidecar 容器。
4. `GET .../health` 探活；`POST .../stop` 注销登记（不触碰客户端）。

**预期**：激活后 `status=running`、`socks_addr` 为空；平台 API 经宿主路由可达；
生命周期循环对 host 只做探活与 idle 注销，不自动激活、不自动重连。

**判据**：探针目标可达且在登记网段内；host 活跃期间启动其他连接被 422 拒绝；
stop 后账号绑定 fail-closed 报错（绝不静默直连）。

**兜底**：探针失败 → `error/host_probe_failed`，检查客户端是否已启动、网段登记是否正确；
客户端断线 → health 报 `degraded`（只回报，不重连）；要改走 sidecar 连接须先 stop host。

### 安全注记

- VPN 配置/密钥只放 `secrets/`（gitignored），正文不进文档/日志/截图；`config_ref`/`container_name` 序列化时 `json:"-"`。
- sidecar 只读挂载配置；出口围栏只放行登记网段 + 隧道封装端点 + 回环 + 已建立连接，其余 DROP。
  OpenVPN 用 `route-nopull` + 剥离配置内 `redirect-gateway`/`route` 行 + 显式 `ip route`，只装登记网段。
- 靶场密钥临时生成、用后即删，不入 `secrets/`、不入库。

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
