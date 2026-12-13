# 部署手册（本机 Docker 与 Arena 托管交付）

> 状态型文档：记录当前脚本的操作方式，不维护活实例清单。全部命令从当前克隆的仓库根执行。
> 构建、部署、重启、停止和数据销毁均需单独授权；本手册不是执行授权。
>
> **端口提示**：本机若同时运行上游 ARTEX（8787/8788/5173），CTFTutor 的 compose 与服务脚本
> 使用 9787/9788/5174；容器内监听仍是 8787/8788。

## 交付形态总览

同一条主干、同一批源码，靠构建目标与环境变量分流，**不按形态开分支**。

| 形态 | 交付物 | 谁运行 | 入口 |
|---|---|---|---|
| 本机热更新开发 | 宿主 Go + 前端 dev server + 容器 PG | 本机 | `./dev.sh` |
| 自建镜像 compose 栈 | 完整平台（Web + API + PG + 工具链） | 本机 Docker | `docker compose build && docker compose up -d` |
| 验收/演示栈 | 同上，独立容器名与卷 | 本机 Docker | `scripts/start.sh` |
| runner 发布验收栈 | 四镜像 + 清单 `manifest-<sha>.json` | 本机 Docker（internal 网络） | `scripts/build-runner-release.sh` |
| **Arena 镜像托管（hosted_agent）** | **只有 `ctftutor-worker` 一个二进制的镜像** | **外部平台按 attempt 拉起** | `scripts/build-arena-worker.sh` |
| Arena interactive | 同一 worker 镜像 | CTFTutor 本机 docker 注入 token | 见 [arena-image-contract.md](arena-image-contract.md) |

前四种是**自托管整套平台**（有入站端口、数据库卷与 `/setup` 管理员）；后两种是**托管交付**，
只交付 worker 镜像：无入站端口、无数据库、无 Web，容器退出码即结果。

## 本机热更新开发

在 Git Bash 中从仓库根运行 `./dev.sh`。需要本机 Go、Node、前端依赖及可用的 `ctftutor-postgres` 容器；数据库未就绪时脚本退出，不继续启动半套服务。

- 前端固定使用 Webpack dev，避免 Windows 上 Turbopack 的 CSS 子进程初始化失败；不影响静态导出的构建配置。
- 默认 HTTP / 流量代理 / 前端端口为 `9787` / `9788` / `5174`。可用 `CTF_DEV_HTTP_PORT`、`CTF_DEV_PROXY_PORT`、`CTF_DEV_WEB_PORT` 覆盖；三端口必须不同，禁止使用上游的 `8787` / `8788`。
- 启动前检查监听端口；冲突时打印端口和 PID，以非零状态退出，不终止占用者。先核实残留进程归属，再关闭旧开发终端重试。
- 安装 Air 时保留 Go 热重载；没有 Air 时退回 `go run`，Go 修改需手动重启。前端保存触发 HMR。
- `Ctrl-C` 或 TERM 只清理本次脚本持有的进程树；Git Bash PID 先解析成 Windows PID，避免误杀或残留。任一子进程退出时同时收尾另一侧并保留退出码。
- 启动后确认三个端口、单个后端进程及 `/api/health`；页面 200 不能代替登录后的功能验收。数据库测试的独立库和 skip 语义见 [architecture.md](architecture.md)，本脚本不改变测试语义。

## 镜像：自建，不拉上游

上游 `autumn27/artex` 镜像已不可拉取。本仓库用多阶段 `Dockerfile` 自建两个运行时镜像：
前端静态导出与 Go 编译都在镜像内完成。

- **默认 `ctf-toolbox-slim:local`**：Web/Pwn + Playwright/Chromium + Python CTF +
  rizin/upx + nmap/gdb/binwalk/binutils/wabt 等核心工具。
- **完整 `ctf-toolbox:local`**：在 slim 上补 tshark、sleuthkit/testdisk、JDK、Ghidra/jadx、
  decompyle3/volatility3 等取证与 Java 逆向工具。

`CTF_IMAGE_VARIANT` 选择 target（`ctf-toolbox-slim` / `ctf-toolbox`），
`CTF_APP_IMAGE` 选择镜像 tag；默认两者对齐到 slim。Web 管理页的镜像构建/切换尚未实现，
当前通过 compose 或 `scripts/start.sh` 的环境变量切换。

**阶段冻结（2026-12-04）**：本轮后续开发使用
`ctf-toolbox-slim:stage-20261204`（完整版 `ctf-toolbox:stage-20261204`），
不重建镜像；应用改动走 `./dev.sh`。镜像 ID、工具边界与验收证据见
[checkpoints/2026-12-04-tool-image-stage.md](checkpoints/2026-12-04-tool-image-stage.md)。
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

- Ghidra/jadx、rizin/upx、npm 与 Playwright 下载需要构建期 HTTPS 代理
  （Docker Desktop 用 `host.docker.internal`）。apt 使用阿里云源直连，不要把 HTTP 流量也塞进代理：

```bash
docker compose build \
  --build-arg HTTPS_PROXY=http://host.docker.internal:7897
# 完整镜像
CTF_IMAGE_VARIANT=ctf-toolbox CTF_APP_IMAGE=ctf-toolbox:local \
  docker compose build --build-arg HTTPS_PROXY=http://host.docker.internal:7897
```

## 构建与启动

```bash
cp .env.example .env      # 按需改 POSTGRES_PASSWORD 与 LLM 配置
docker compose build      # 默认 ctf-toolbox-slim；首次较久
docker compose up -d
curl -fsS --noproxy '*' http://127.0.0.1:9787/api/health   # 期望 {"ok":true}
```

完整工具链（含 tshark/Ghidra/jadx 等）：

```bash
export CTF_IMAGE_VARIANT=ctf-toolbox CTF_APP_IMAGE=ctf-toolbox:local
docker compose build --build-arg HTTPS_PROXY=http://host.docker.internal:7897
docker compose up -d
```

compose 服务名 `ctftutor`（+ `postgres`），`build.target` 默认
`ctf-toolbox-slim`，可用 `CTF_IMAGE_VARIANT` 切到 `ctf-toolbox`；
镜像 tag 用 `CTF_APP_IMAGE` 指定，`pull_policy: never`。
容器内端口 8787/8788，宿主映射 9787/9788。

## 启动后

访问 http://localhost:9787，首次进 `/setup` 设置管理员用户名与密码。
之后用 setup 时设置的用户名登录，不是固定用户名；已有账号沿用其实际用户名。

| 端口 | 用途 | 暴露范围 |
|---|---|---|
| 9787（宿主 → 容器 8787） | 前端 + API + SSE | 0.0.0.0 |
| 9788（宿主 → 容器 8788） | 任务代理（不录制流量） | 仅 127.0.0.1 |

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
Windows 检出遵循根 `.gitattributes`：shell 脚本和 Dockerfile 使用 LF，批处理使用 CRLF。
镜像内脚本明明存在却报 `exec /app/start.sh: no such file or directory` 时，先检查 shebang 是否含 `\r`；不要以改入口或无限重启替代修复行尾。

## 镜像备份与迁移

自建镜像没有远程 registry，离线备份/迁移用 `docker save` / `docker load`：

```bash
docker save ctf-toolbox-slim:local | gzip > ctf-toolbox-slim.tar.gz   # tag 随镜像一起保存
docker load < ctf-toolbox-slim.tar.gz                                  # 目标机恢复同名 tag
```

完整镜像备份把标签换成 `ctf-toolbox:local`。镜像 tar 只含程序与工具链，不含业务数据：
迁移或回滚时另带 `data/`（含 `jwt.key`）与数据库导出
（`docker exec ctftutor-postgres pg_dump -U artex artex | gzip > pg.sql.gz`）。

从仍提供旧企业管理与流量记录的版本升级时，首次启动会自动移除退役表。升级前先备份数据库和 `data/`，在独立数据库中恢复备份并验证升级；独立库未通过，不要启动新版本连接在用数据库。仅回退镜像不会恢复已删除的数据，回滚需使用升级前的备份。逐步迁移、异库演练与回滚切换见
[生产数据库迁移与回滚计划](plans/2026-12-04-prod-db-migration.md)。

## 一键脚本 `scripts/start.sh`

`scripts/start.sh` 把镜像构建、PG 启动、健康检查封装起来，用于**验收与演示**。
日常开发不用它，走 [../AGENTS.md](../AGENTS.md) 的 `./dev.sh`。

```bash
./scripts/start.sh                 # 确保 slim 镜像存在 + 前台启动，默认 http://127.0.0.1:9787
./scripts/start.sh -d              # 后台启动
./scripts/start.sh -d --port 9887  # 换 HTTP 端口（默认 9787 被占用时）
./scripts/start.sh --no-image      # 不建镜像：容器内编译 dist/ctftutor 挂载运行（快速迭代，无工具链）
./scripts/start.sh status          # 看容器状态与实际访问地址
./scripts/start.sh logs            # 跟随日志
./scripts/start.sh stop            # 停止，数据保留（再 start 即恢复）
./scripts/start.sh clean           # 销毁容器 + 数据库卷 + data/（会丢账号与题库）
./scripts/start.sh build-only      # 只构建（默认 slim；--no-image 时产 dist/ctftutor），不启动
CTF_IMAGE_VARIANT=ctf-toolbox ./scripts/start.sh -d  # 切换完整工具链镜像
```

首次启动后访问 `/setup` 设置管理员用户名与密码；之后 `/login` 用该账号登录。PG 默认映射到宿主机
`127.0.0.1:5433`（避开常被占用的 5432），数据在 docker 卷 `ctftutor-pgdata` 与 [../data](../data)。

**与 compose 栈不是同一套**：本脚本用容器 `ctftutor` + 卷 `ctftutor-pgdata`，compose 用
`ctftutor-ctftutor-1` + 卷 `ctftutor_pgdata`。两者会争抢 9787，本地联调前先
`docker compose stop ctftutor`。`--no-image` 底座是 `golang:1.26`，无 node/playwright/nmap，
browser MCP 与外部工具不可用，只适合改 Go 代码时快速重启。

## runner 发布验收栈

本机受控实验版的隔离评测栈：自己的 compose project（`ctftutor-runner-acceptance`）、验收库、
网络与配置源，与上面的 compose 栈、`scripts/start.sh` 都不是同一套。
**细节 owner 是 [../deploy/runner/README.md](../deploy/runner/README.md)**——构建与清单字段、
环境变量、隧道入口、失败分类、临时配置清理、回滚流程都在那里，这里只给入口与边界。

```bash
scripts/build-runner-release.sh                 # 构建四镜像并写清单 dist/runner-release/manifest-<sha>.json
node scripts/verify-runner-release.mjs          # 清单 vs 本机镜像 ID/标签、源码提交、容器内客户端版本
docker compose -f deploy/runner/docker-compose.runner.yml up -d   # 先 export 清单里的三个镜像变量与验收库口令
```

- 镜像身份只来自清单 `manifest-<sha>.json`，命令里不要写死标签；旧 `ctftutor:local`、
  `ctftutor-runner:local` 是上一批恢复点，不是本栈输入。
- runner 只挂 internal 网络、不发布宿主端口，管理入口经显式回环隧道容器进入；
  数据库与出口组件同样不发布端口，出口默认拒绝，只放行清单声明的模型 `host:port`。
- 不挂 docker socket、开发 `data/`、`skills/`；CLI 配置只从只读源复制四个声明文件。
- 停栈用 `docker compose -f deploy/runner/docker-compose.runner.yml down`；
  `down -v` 会连本栈验收库一起删（不涉及开发库）。
- 真实 Claude/pi 调用、凭据复制与正式切换须逐次授权；未授权时只跑假 CLI 与本地 fixture。

## Arena 镜像托管交付（hosted_agent）

把 `ctftutor-worker` 单一二进制打成镜像，交给长亭 Cyber Arena 托管运行。**细节 owner 是
[arena-image-contract.md](arena-image-contract.md)**——环境变量、端点、退出码、失控面防护与
线上实测都在那里，本节只给入口与边界。

```bash
scripts/build-arena-worker.sh                    # 构建并打本地标签 ctftutor-arena-worker:<提交短哈希>[-dirty]
scripts/build-arena-worker.sh --base <镜像>      # 换工具链底座（默认冻结的 ctf-toolbox-slim:stage-20261204）
scripts/build-arena-worker.sh --tag <tag>        # 指定镜像 tag
scripts/build-arena-worker.sh --push <仓库前缀>  # 推送属对外发布，须单独授权
```

- 镜像 = 冻结工具链底座 + 交叉编译的 `ctftutor-worker` + 只读 `skills/`（离线知识库）；`deploy/arena/Dockerfile` 的 ENTRYPOINT 就是该二进制，与平台任务容器共用同一份工具链。
- 平台侧三步：Harness 镜像页登记（平台解析摘要并推到平台仓库）→ 夺旗猫（participant）绑定镜像并映射模型出口变量 → 平台内置连通性测试；正式 attempt 仍由 `POST /v1/competitions/{id}/attempts` 创建。
- 平台运行时没有通用外网：镜像内不能下载或安装工具，解题只能用镜像里已有的工具。
- interactive 变体：CTFTutor 本机 docker 起同一镜像并注入 solver token（`ARENA_INTERACTIVE=1`，`ARENA_CHALLENGE_UNIQUE_CODE` 限定单题），与 hosted 共用 solver 模式代码，只换任务来源。
- 已登记镜像即已发布版本：回滚靠平台换绑 participant，不靠改代码。镜像身份由 tag（提交短哈希）决定，脏检查只覆盖 `cmd/ctftutor-worker worker executor platform/solver go.mod go.sum third_party deploy/arena`。
- 上传、登记、换绑与连通性测试都是平台写操作，逐次授权；本手册不是执行授权。

## Windows 本机连接器

在 Windows 上执行本机 Claude/pi 的用户态连接器（不装服务、不自启、不需要管理员）。
**细节 owner 是 [windows-connector.md](windows-connector.md)**——安装、`pair`/`serve`、发现、快速添加、
授权撤销、停止清理与故障分类都在那里，这里只给入口与边界。

```bash
scripts/build-windows-connector.sh   # 交叉编译 cmd/ctftutor-connector 并写 dist/windows-connector/manifest-<sha>.json
dist/windows-connector/ctftutor-connector.exe version   # 与清单 source.version / target 对账
```

- 产物只含 exe + 清单 + `SHA256SUMS`，不含配置、密钥、token 或配对码；清单是唯一身份来源。
- 连接器主动长轮询平台，平台不下发自由命令、不扫描宿主；宿主执行是**受信任 Windows 执行，非沙箱**，
  ScopeGuard 仍只管平台探针，不能阻止 CLI 自身联网。
- Windows 连接默认不绕过权限、派题前需连接级一次性授权，固定评测集拒绝该执行位置。
- 真实 Claude/pi 调用与 provider 费用须逐次授权；当前运行领取接线未完成，先用配对 + 发现做联调。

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
| `CTF_VPN_SECRETS_DIR` | 后端读写配置的目录 | 缺省 `<keyDir>/secrets/vpn` | `/app/vpn-secrets` |
| `CTF_VPN_SECRETS_HOST_DIR` | sidecar `-v` 的宿主侧源前缀（daemon 解释） | 留空（与上一致） | 宿主 `secrets/vpn` 路径 |
| `CTF_VPN_DOCKER_NETWORK` | 非空=容器栈：sidecar 加入该网络、用容器 IP | 留空 | `ctftutor-net` |
| `CTF_VPN_SIDECAR_IMAGE` | sidecar 镜像名 | 缺省 `ctftutor-vpn-sidecar:latest` | 同左 |
| `CTF_VPN_IDLE_SECONDS` | refcount=0 持续多久自动 stop | 缺省 600（10min） | 同左 |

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
CTF_VPN_LAB=1 CTF_PG_DSN='...dbname=artex_test_xxx...' \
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
  CTF_PG_DSN='host=127.0.0.1 port=5433 user=artex dbname=<你的库> sslmode=disable password=<口令>' \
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
go test ./platform/... ./probe/ ./server/   # CTF_PG_DSN 指向独立测试库（库名含 test）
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

- 2026-11-20 新增「Windows 本机连接器」小节：构建入口、产物身份与宿主执行边界；安装/配对/排障细节归 `docs/windows-connector.md`。
- 2026-11-19 新增「runner 发布验收栈」小节：入口命令、隔离边界与停栈方式；构建/清单/失败分类细节归 `deploy/runner/README.md`。
- 2026-11-18 P0 自建镜像落地：compose 改 `build:` + 服务名 `ctftutor`，删 override/bench/install.sh/update.sh，`scripts/start.sh` 默认走 `ctftutor:local`（`--no-image` 保留挂载路径），本手册同步重写。
- 2026-11-16 从 `AGENTS.md` 下沉「一键脚本 start.sh」小节（含与 compose 栈的容器/卷/端口差异警告）。
- 2026-11-08 首次建立：基于源码完成本机 Docker 部署，记录上述步骤与排障项。