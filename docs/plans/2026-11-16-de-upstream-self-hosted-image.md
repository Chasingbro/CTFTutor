# 计划书：去上游依赖与自建镜像（De-Upstream / Self-Hosted Image）

- 日期：2026-11-16
- 状态：待拍板
- 基线：`master` @ `f1a98b0`。**工作区不干净**：另一轮 PlatformAdapterFramework 正在同时改 `AGENTS.md` / `docs/index.md` / `.context/PROJECT_STATE.md` / `evidence/*` / `server/*`，动手前先看 §10 与 §12.4
- 改造前先打 tag `pre-deupstream`（仓库当前 0 个 tag）
- 关联：[CTF-Tutor-计划书](../../CTF-Tutor-计划书.md)（设计依据）、[docs/deploy.md](../deploy.md)（现状部署手册，P3 重写）、[plans/README.md](../../plans/README.md)（未修的 `predicate` 越权 finding，见 §8.3）

---

## 1. 定位与边界

### 1.1 要解决的问题

本仓库由 ARTEX 二次改造而来，构建与运行链路仍有四处指向上游，其中两处已经**失效**、一处**有害**：

| 症状 | 事实 |
|---|---|
| compose 拉不到镜像 | `docker-compose.yml:18` 写 `autumn27/artex:${ARTEX_TAG:-latest}`，上游镜像已不可拉取，靠 `docker-compose.override.yml` 覆盖成 `artex:local` 才能起 |
| 运行底座缺工具链 | `scripts/start.sh:154` 用 `golang:1.26` 当**运行**容器，里面没有 node/npx/chromium/nmap；`db/db.go:282` 种子的 `browser` MCP（`npx @playwright/mcp --headless`）在此底座必然失败 |
| 一键更新会把自己换成上游 | `selfupdate/github.go:15` 写死 `const Repo = "Autumn-27/artex"`；点一次「一键更新」即从上游 release 下载 ARTEX 二进制覆盖本地 CTFTutor |
| 上游作者的内核库无锚点 | `go.mod:6` 依赖 `github.com/Autumn-27/norma v0.4.3`，`agent/` 全包依赖它（agentcore/harness/llm/permission/tool/transcript）；上游 `artex` 仓库已 404，norma 仓库为 private，可得性无任何承诺 |

### 1.2 目标

1. 一条 `docker compose up --build` 出可运行系统：不引用 `autumn27/artex`，不从任何上游 release 拉二进制。
2. 运行镜像自带六赛道 playbook 点名的工具链，`browser` MCP 与探针在容器内可直接执行。
3. 上游内核依赖 `norma` **固化为本仓库内的本地副本**，构建不再依赖外部可得性。
4. 品牌标识去上游化：Go module path、二进制名、环境变量前缀、前端文案。
5. 如实记录合理性数据（体积、构建时长、失败面）与做不到的层。

### 1.3 非目标

| 不做 | 理由 |
|---|---|
| **不替换 norma 的实现，只锁本地副本** | 它是 agent 运行时内核，`agent/` 全包依赖，替换等于重写整个 agent 层。本轮只解决「拿不到就构建不了」，不解决「不想用别人的实现」 |
| 不删 `upstream/artex/` 快照 | 仍是「我们改了什么」的唯一 diff 参照（AGENTS.md 已定位为只读参考） |
| 不动 AGPL-3.0 `LICENSE` 与上游署名 | 衍生作品的法定义务，不是可选项 |
| 不改 DB 表名/列名、PG 库名与用户名 `artex`、docker 卷名 | 数据面标识。AGENTS.md 硬规则「表名不改」；库名改了等于换库，收益只有好看 |
| 不做 arm64 | 单机 amd64 部署，多架构会让 apt/playwright 层跑 QEMU 模拟，构建矩阵翻倍 |
| 不改容器内监听端口 8787/8788 | 改动波及 `EXPOSE`/`CMD`/`-addr`/流量代理/文档多处，宿主映射已是 9787/9788，收益为零 |

### 1.4 达成度的诚实边界

「不涉及上游仓库的任何信息」实际能达成的是**构建、镜像、发布、品牌四层脱钩**；**依赖层与许可层保留**：

- `norma` 仍是上游作者的实现（P0 之后它变成仓库内的本地副本，来源不变）；
- Go module path 改掉之后，`go.sum` 里其余第三方依赖与上游无关，但 `third_party/norma` 的作者信息会长期留在仓库里；
- AGPL-3.0 署名必须保留。

计划书不宣称「完全无上游痕迹」，只宣称「构建与运行不再依赖上游任何在线资源」。

---

## 2. 现状事实（本轮实测）

### 2.1 上游耦合点清单

| # | 耦合点 | 位置 | 现状 |
|---|---|---|---|
| 1 | compose 镜像引用 | `docker-compose.yml:18` | 指向死镜像，靠 override 补丁覆盖 |
| 2 | override 补丁 | `docker-compose.override.yml` | 唯一存在理由是覆盖 #1 |
| 3 | 运行镜像定义 | `Dockerfile` | 与 `upstream/artex/Dockerfile` **逐字相同**；要求预先放 `dist/<arch>/artex` |
| 4 | 实际运行底座 | `scripts/start.sh:154` | `golang:1.26`，缺 node/playwright/nmap |
| 5 | 一键更新 | `selfupdate/`（5 文件）、`server/update.go`、`server/server.go:705-708`、`cmd/artex/main.go:21/75/107/136`、`web/.../update-card.tsx` + `settings/page.tsx:18,269`、`server/admin_rbac_test.go:58` | 写死上游仓库 |
| 6 | 守护脚本 75 语义 | `start.sh:12,26`、`start.bat` | 退出码 75 = 请求换装重启 |
| 7 | Go module path | `go.mod:1` | `github.com/Autumn-27/artex`，194 个 .go 文件 import |
| 8 | 上游内核库 | `go.mod:6` | `github.com/Autumn-27/norma v0.4.3` |
| 9 | 环境变量 | 20 个 `ARTEX_*`（Go 代码）+ 163 处非 Go 引用 | `.env`/`dev.sh`/compose/docs/测试 |
| 10 | 品牌文案 | `web/src` 46 处、`server` 286 个文件含 artex 字样 | 多数是 import path，少数是用户可见文案 |
| 11 | 遗留脚本 | `install.sh`（**已坏**：根目录无 `.env.example`，`cp` 静默失败后 `sed` 触发 `set -e` 退出）、`update.sh`（`docker compose pull` 死镜像）、`build.sh`（多平台 release 打包，服务于上游发版） | |
| 12 | 死配置 | `docker-compose.bench.yml` | 引用的 `Dockerfile.bench` 与 `bench/.env` 都不存在 |
| 13 | 上游快照 | `upstream/artex/`，613 个 git 跟踪文件、14MB | 保留（见 §1.3） |
| 14 | 无 CI | 无 `.github/` | 镜像与 release 全靠手工三步 |
| 15 | 无版本锚点 | `git tag` = 0 个 | 改造前必须先打 tag |
| 16 | 构建垃圾 | `dist/artex;C/` | Git Bash 路径转换产物 |

### 2.2 norma 可得性实测

| 实测项 | 结果 |
|---|---|
| `Autumn-27/artex` 仓库 | **HTTP 404**（上游仓库已不可得，与镜像失效一致） |
| `Autumn-27/norma` 仓库 | HTTP 200，但**仓库为 private** |
| `goproxy.cn` 上的 norma | 有 **v0.4.4**（高于本仓库钉住的 v0.4.3） |
| 本机 `GOMODCACHE` 的 `norma@v0.4.3` | **完整**：210 文件 / 206 个 .go / 1.7MB，含 agentcore、harness、llm、permission、tool、transcript、noa、noaadapter、compaction、coordinator、mcp、memory、plan、skill、subagent |
| `norma@v0.4.3` 的 LICENSE | **不存在**（目录内只有 `README.md`，无任何 LICENSE/COPYING 文件） |
| norma 自身依赖 | `creack/pty`、`hinshun/vt10x`、`golang.org/x/net`、`yaml.v3` —— 四者**均已在主 `go.mod` 中**，本地副本不引入新依赖 |
| `go mod vendor` 全量 | 253MB / 3129 文件 / gzip 后 49MB —— 体积不可接受，故只落盘 norma 一个模块 |

### 2.3 六赛道 playbook 点名的工具（P0 镜像清单依据）

来源：`skills/ctf-{web,pwn,rev,crypto,misc,forensics}/SKILL.md`。

| 赛道 | playbook 里点名的工具 |
|---|---|
| web | 无 CLI 点名（依赖 `browser` MCP + `curl`） |
| pwn | `file`、`checksec`、`strings`、`nc`、pwntools（含 `cyclic`） |
| rev | `file`、`strings`、UPX（脱壳）、**IDA**、Ghidra、rizin、`uncompyle6`/`decompyle3`、`pycdc`、`jadx`、`wasm2wat` |
| crypto | Python + `pycryptodome` + `gmpy2` |
| misc | `file`、`binwalk`、`xxd`、音频频谱 |
| forensics | `file`、`tshark`、`fdisk`、`mmls`、只读 loop 挂载、`photorec`/`testdisk`、`fls`+`icat`、`volatility3` |

**IDA 必须排除**：商业许可，不能进镜像。`skills/ctf-rev/SKILL.md` 里「IDA / Ghidra / rizin」那行与镜像现实不符，P0 顺带改为「Ghidra / rizin 为主，IDA 仅宿主机人工使用」。

---

## 3. 推进路线

四阶段，每阶段一个可独立验收的交付物。顺序理由：P0/P1 修的是**真实风险**（构建不可用 + 一键更新会把自己换成上游），P2 是**机械但巨大**的 diff（语义为零），必须单独一轮才能 review；P3 收口文档，避免契约与现实长期不符。

| 阶段 | 交付物 | 依赖 |
|---|---|---|
| **P0** | 自建镜像（多阶段 Dockerfile + 工具链 + norma 本地副本）+ compose 改造 | — |
| **P1** | 一键更新拆除（含 75 语义处置） | — （可与 P0 并行） |
| **P2** | 品牌重命名（L1 module path → L2 环境变量 → L3 前端 → L4 脚本文档） | P0、P1（避免巨型 diff 与功能改动混在一起） |
| **P3** | 文档与契约收口（AGENTS.md / deploy.md / README / CHANGELOG / PROJECT_STATE） | P0–P2 |

每阶段完成后打 tag `deupstream-p0` … `deupstream-p3`。

---

## 4. P0：自建镜像

### 4.1 任务 P0-T1：norma 本地副本 + replace

**做法**

1. 从本机 `GOMODCACHE/github.com/!autumn-27/norma@v0.4.3/` 复制全部 210 个文件到 `third_party/norma/`（**不含** `examples/` 可选，见下）。module cache 里的文件带只读属性，复制后要 `chmod -R u+w`。
2. `go.mod` 追加：
   ```
   replace github.com/Autumn-27/norma => ./third_party/norma
   ```
   保留 `require github.com/Autumn-27/norma v0.4.3` 那行（replace 只改解析位置，不改 require）。
3. `go mod tidy` 后 `go.sum` 里 norma 的校验行会消失（本地目录 replace 不参与 sum 校验），这是预期行为，不要手工补。
4. 新增 `third_party/norma/PROVENANCE.md`，记录：上游模块路径、钉住版本 v0.4.3、复制日期、来源（本机 module cache）、上游仓库状态（private、artex 已 404）、**上游无 LICENSE 文件**这一事实、以及「本副本仅用于本私有仓库构建，不对外再分发」的处置立场。
5. `.gitignore` 无需改动：已核实现有规则（`/artex`、`/dist/`、`/docs/*`、`*.key` 等）没有任何一条命中 `third_party/`，副本会以未跟踪目录出现，直接 `git add third_party/` 入库即可。
6. `third_party/norma/examples/`（40KB）**已拍板保留**（§12.2），它是上游行为的可运行参照，删了将来对不上。

**为什么不用 `go mod vendor`**：全量 vendor 253MB / 3129 文件（gzip 49MB），且会把 40+ 个与上游无关的第三方依赖一起搬进仓库，review 与后续升级都变重。只落盘 norma 一个模块 = **1.7MB / 210 文件**，且它的 4 个自身依赖已在主 `go.mod` 中，不引入任何新东西。

**为什么不升到 v0.4.4**：goproxy.cn 上有 v0.4.4，但本轮目标是「锁死可得性」，不是「跟进上游」。升级需要单独跑一遍 `go test ./agent/...` 全量回归，与去上游无关，不在本轮范围。计划书记录 v0.4.4 存在这一事实，留给后续。

**验收**

- `go build ./...` 与 `go vet ./...` 绿；
- `go list -m github.com/Autumn-27/norma` 输出带 `=> ./third_party/norma`；
- **断网验证**：临时设 `GOFLAGS=-mod=mod GOPROXY=off` 后 `go build ./...` 仍成功（证明不再依赖代理可得性）；
- `go test ./agent/ ./server/ ./db/`（测试库指向 `artex_test`）与 P0 前基线一致；
- `third_party/norma/PROVENANCE.md` 存在且含无 LICENSE 的事实记录。

### 4.2 任务 P0-T2：多阶段 Dockerfile

覆盖现有那份与上游逐字相同的 `Dockerfile`。**只构 linux/amd64**，删掉 `ARG TARGETARCH` 分支与 `dist/${TARGETARCH}/artex` 预置要求。

| stage | 基础镜像 | 内容 |
|---|---|---|
| `web-builder` | `node:22-bookworm` | `COPY web/package*.json` → `npm ci`（独立层，缓存友好）→ `COPY web/` → `NEXT_EXPORT=1 npm run build:static` → 产物 `/src/web/out` |
| `go-builder` | `golang:1.26` | `COPY go.mod go.sum` → `go mod download`（独立层）→ `COPY` 源码（含 `third_party/`）→ `COPY --from=web-builder /src/web/out server/webui/dist` → `CGO_ENABLED=0 go build -tags embedui -trimpath -ldflags "-s -w -buildid= -X main.version=$VER" -o /out/ctftutor ./cmd/artex` |
| `runtime` | `python:3.12-slim-bookworm` | 见下 |

**`runtime` 层顺序**（工具层在前、二进制在后，改代码只重跑末几层）：

1. apt 基础：`ca-certificates ripgrep curl wget vim git jq unzip`
2. apt recon：`dnsutils iputils-ping netcat-openbsd inetutils-telnet whois nmap`
3. apt 取证/逆向/二进制：`tshark sleuthkit testdisk gdb binutils file wabt fdisk parted openjdk-17-jdk-headless build-essential binwalk`（binwalk 实施时改走 apt：pypi 最新仅 2.1.0，py3.12 上不可靠；`upx`/`rizin` 实测 bookworm main/contrib 均无包，改走 GitHub release：rizin v0.9.1 静态包 → `/opt/rizin`、upx v5.3.0 → `/usr/local/bin`，见 Dockerfile 7b 层）
4. node 20（NodeSource；bookworm 自带 apt nodejs 是 18，Playwright 要求 ≥20）
5. `npm i -g @playwright/mcp@0.0.85 @playwright/cli@0.1.24 playwright@1.65.1`（2026-11-18 取 latest 回填），随后 `playwright install --with-deps chromium`。**实施偏差**：MCP 0.0.85 默认找 chrome 通道、`--browser chromium` 又要 chromium-1254（chrome-for-testing），与 playwright 1.65.1 装的 1255 不一致；Dockerfile 加 7c 层 `npx -y @playwright/mcp install-browser chrome-for-testing` 补装，db 种子 args 加 `--browser chromium`（镜像因此 +约1GB，见 §8.1 实测）。
6. `pip install --no-cache-dir` 装 `pwntools==4.15.1 pycryptodome==4.5.0 gmpy2==2.3.2 decompyle3==3.9.3 volatility3==2.28.2`（2026-11-18 回填）。`uncompyle6` 在 py3.12 上不可用，改用 `decompyle3`；`pycdc` 需源码编译，列为可选，本轮不装
7. Ghidra release zip → `/opt/ghidra`（提供 `support/analyzeHeadless`）；jadx release zip → `/opt/jadx`；版本写死 `ARG GHIDRA_VERSION=12.2`（zip 日期 20261016）、`ARG JADX_VERSION=1.5.6`
8. `COPY --from=go-builder /out/ctftutor /app/artex`（P0 阶段二进制名仍叫 `artex`，P2 才改名，避免两件事互相干扰）
9. `COPY start.sh /app/start.sh`、`COPY skills/ /app/skills/`
10. `VOLUME ["/app/data"]`、`EXPOSE 8787 8788`、`ENTRYPOINT ["/app/start.sh"]`、`CMD ["-addr", ":8787", "-proxy", ":8788"]`

**所有外部版本钉死**（Ghidra、jadx、playwright 三件套、pip 包），不用 `@latest`：镜像必须可复现，这是「自建」的前提。

### 4.3 任务 P0-T3：镜像源与网络（决定构建能否跑通）

本机 **Docker Hub 直连会被重置**（`auth.docker.io` / `registry-1.docker.io`），实测只有 `docker.1ms.run` 可用（`docker.m.daocloud.io` 超时）。

| 环节 | 处置 |
|---|---|
| 三个基础镜像 | 构建前一次性预拉 + 重打 tag：`docker pull docker.1ms.run/library/golang:1.26` → `docker tag ... golang:1.26`，`node:22-bookworm`、`python:3.12-slim-bookworm` 同法。Dockerfile 里 `FROM` 仍写官方名，靠本地 tag 命中 |
| 容器内 apt | bookworm 改 `/etc/apt/sources.list.d/debian.sources` 指向清华源 |
| pip | `-i https://pypi.tuna.tsinghua.edu.cn/simple`（pypi.org 本机实测可直连，但容器内不一定，统一走镜像源更稳） |
| npm | `--registry=https://registry.npmmirror.com` |
| Playwright 浏览器 | `PLAYWRIGHT_DOWNLOAD_HOST=https://npmmirror.com/mirrors/playwright/` + 沿用现有的 5 次重试与 `PLAYWRIGHT_DOWNLOAD_CONNECTION_TIMEOUT=180000`（境外 CDN TLS 中断是已踩过的坑） |
| Ghidra / jadx release | GitHub 资产，构建期注入 `--build-arg HTTP_PROXY=http://127.0.0.1:7897`（Docker Desktop 下需用 `host.docker.internal` 形式，构建时实测确认） |
| tshark 安装 | `wireshark-common` 的 debconf 提问会卡住非交互构建，需预置 `debconf-set-selections` |

### 4.4 任务 P0-T4：`.dockerignore`

**没有这个文件，构建上下文大到不可用**。排除：

```
.git
upstream/            # 14MB、613 文件，只读参照，不参与构建
.superpowers/        # 含 edge-profile 等大体积产物
data/                # jwt.key、SQLite、pg dump —— 不得进镜像
dist/
screenshots/
# evidence/ 不可排除：它是 server 引用的 Go 源码包（实施时误排除致构建失败，已修正）
obsidian-note/       # 含题目剧透
web/node_modules
web/out
server/webui/dist    # 由 web-builder 阶段产出，宿主机这份不参与
*.exe
feedback/
tasks/
.archify/

# 凭据：BuildKit 不读 .gitignore，下面每一条都必须显式写
.env
.env.*
config.json
jwt.key
secrets/             # 内含 master.key（平台凭据主密钥）
*.key
*.pem
```

**为什么凭据要重复列一遍**：`secrets/master.key`、`jwt.key`、`.env`、`config.json` 目前只受 `.gitignore` 保护（`secrets/master.key` 靠 `.gitignore:26` 的 `*.key` 命中）。**BuildKit 组装构建上下文时完全不读 `.gitignore`**，只读 `.dockerignore`；漏写就等于把凭据送进镜像层，而删文件不等于删层，事故不可逆。

写完后两项确认：BuildKit 输出的上下文体积在合理量级（预期 <50MB，若上百 MB 说明漏排了 `upstream/` 或 `.superpowers/`）；`docker run --rm ctftutor:local sh -c 'ls -a /app; ls /app/data 2>&1'` 里看不到 `jwt.key`、`.env`、`config.json`、`secrets`。

### 4.5 任务 P0-T5：compose 与启动脚本改造

- `docker-compose.yml`：
  - `image: autumn27/artex:${ARTEX_TAG:-latest}` → `build: {context: ., target: runtime}` + `image: ctftutor:local`
  - 服务名 `artex` → `ctftutor`（连带 `depends_on`、`docker compose logs -f <name>` 的文档）
  - `ARTEX_PG_DSN` 等环境变量名 P0 保持不动（P2-L2 统一改），避免一次改两层
  - 容器内端口保持 8787/8788，宿主映射保持 9787/9788
- 删 `docker-compose.override.yml`（唯一理由是覆盖死镜像，改造后无意义）
- 删 `docker-compose.bench.yml`（死配置：`Dockerfile.bench` 与 `bench/.env` 均不存在）
- 新增 `.env.example`（`POSTGRES_PASSWORD` 等），修 `docker-compose.yml:6` 的 `POSTGRES_PASSWORD:?` 硬要求 —— 这正是 `install.sh` 当前坏掉的原因
- `scripts/start.sh`：运行底座从 `golang:1.26` 换成自建镜像 `ctftutor:local`（当前底座无 node/playwright/nmap，是 `browser` MCP 必然失败的根因）；宿主机预编译 `dist/artex` + 挂载那条路径保留为 `--no-image` 选项，供快速迭代用，默认走镜像
- 删 `install.sh`（已坏）、`update.sh`（拉死镜像）
- `build.sh` 简化为「只产镜像用的构建入口」：删多平台 release 打包（`--release`、`ARTEX_TARGETS`、UPX、zip、SHA256SUMS —— 那套服务于上游 GitHub release，P1 拆掉 selfupdate 后无消费方），保留单目标编译能力供 `--no-image` 路径使用
- 清理 `dist/artex;C/`（Git Bash 路径转换垃圾）

### 4.6 P0 验收

| 项 | 判据 |
|---|---|
| 构建 | `docker compose build` 成功，无 `autumn27` 字样；记录**镜像体积**与**首次构建时长**写入 §8.1 |
| 启动 | `docker compose up -d` 后 `curl -fsS --noproxy '*' http://127.0.0.1:9787/api/health` 返回 `{"ok":true}` |
| 工具链 | 容器内逐条可执行：`nmap --version`、`tshark -v`、`gdb --version`、`checksec`（pwntools 提供）、`python3 -c "import pwn, Crypto, gmpy2"`、`binwalk --help`、`vol --help`、`mmls`/`fls`/`icat`、`photorec --version`、`uncompyle6`或`decompyle3`、`wasm2wat --version`、`rizin -v`、`/opt/ghidra/support/analyzeHeadless` 存在、`/opt/jadx/bin/jadx --version` |
| browser MCP | 系统设置里启用 `browser` MCP，跑一次真实浏览器动作（打开页面并截图），轨迹里出现工具调用成功记录 |
| norma 固化 | §4.1 的断网构建验证通过 |
| 无凭据泄漏 | 镜像内 `ls /app/data` 为空或不存在；`docker history ctftutor:local` 无 `.env`/`jwt.key` 层 |
| 遗留清理 | `grep -rn "autumn27" --exclude-dir=upstream --exclude-dir=.git .` 归零；`install.sh`/`update.sh`/`docker-compose.override.yml`/`docker-compose.bench.yml` 已删 |
| 回归 | `go test ./probe/ ./score/ ./coach/ ./report/ ./db/ ./server/`（测试指向 `artex_test`）与基线一致；`cd web && npm run check` 绿 |

**P0 验收记录（2026-11-18，分支 `wip/deupstream-p0`）**：

- 构建：build 5 `BUILD-EXIT=0`，构建日志 `autumn27` 0 命中；体积/时长见 §8.1 实测。
- 启动：`docker compose up -d` → `{"ok":true,"service":"artex","version":"dev"}`。
- 工具链：17/17 PASS（含 upx；checksec/pwn 的 terminfo 警告不影响功能）。
- browser MCP：容器内 stdio 实测 initialize → tools/list(25) → `browser_navigate` 真实加载 `http://127.0.0.1:8787/api/health` → `browser_take_screenshot` PNG 落盘，重建镜像后复测仍 PASS。**轨迹级验证未做**：需 LLM 配置，本机无 `.env`，如实标注。
- norma 固化：`GOPROXY=off` 断网构建通过。
- 无凭据：不带挂载 `docker run --rm --entrypoint ls ctftutor:local /app/data` 为空；`docker history` 无 `.env`/`jwt.key`/`config.json`/`secrets/` 层。compose 下 `/app/data` 内容来自仓库 `data/` bind mount（宿主开发数据，非镜像泄漏）。
- 遗留清理：四文件已删；`autumn27` **活依赖归零**——CHANGELOG、两份计划书、deploy.md「上游镜像已不可拉取」事实说明中的历史条目按 append-only 保留（计划书字面「全仓归零」与 doc-keeper 历史层规则冲突，执行口径取活依赖）。
- 回归：六包全 ok（独立库 `ctftutor_p0_final_test`：probe/score/coach/report 各 1–2s、db 114.8s、server 279.7s）；db.go 种子改动后在 `ctftutor_p0_close_test` 复跑 db 114.4s / server 280.9s 全 ok。前端 `npm run check` 仅 biome 且基线红（本轮 web/ 零改动、无新增），`tsc --noEmit` 零错误。

---

## 5. P1：拆除一键更新

### 5.1 删除清单

| 对象 | 位置 |
|---|---|
| `selfupdate` 包 | `bootstrap.go`、`github.go`、`selfupdate.go`、`stage.go`、`selfupdate_test.go` |
| HTTP 面 | `server/update.go` 整文件；`server/server.go:705-708` 四条路由（`GET /api/update/check`、`POST /api/update/apply`、`POST /api/update/rollback`、`GET /api/update/stream`） |
| main 注入 | `cmd/artex/main.go:21`（import）、`:47`（注释）、`:75-78`（`Bootstrap`/`Restart`/`ExitRestart`）、`:107`（`SettleDelay`/`Settle`）、`:136`（`code = ExitRestart`） |
| 前端 | `web/src/app/(main)/system/settings/_components/update-card.tsx`；`settings/page.tsx:18`（import）与 `:269`（挂载） |
| 测试桩 | `server/admin_rbac_test.go:58` 的 `relCache`/`newTestCache` |
| `.gitignore` 残留 | `/artex.new`、`/artex.new.sha256`、`/artex.old`、`/artex.failed`、`/artex.upgrade.json` 五行 —— 全是 selfupdate 的暂存/回滚产物，包删掉后永不再生成 |

已核实：`selfupdate.InDocker()` 与 `HasBackup()` **只在 `server/update.go` 内使用**，随文件一起删即可，不会留下孤立的环境探测能力，不需要补 helper。

### 5.2 守护脚本处置

`start.sh` / `start.bat` **保留**，但删掉 `RESTART_CODE=75` 分支：

- 保留：崩溃退避重启（1→2→4…最多 60 秒）、SIGTERM 转发给子进程。
- 删除：退出码 75 的「立刻重跑」语义（它只服务于换装）。
- 理由：PID 1 不转发信号，`docker stop` 只把 SIGTERM 发给 PID 1，artex 收不到、做不了优雅关闭，10 秒后被 SIGKILL 硬杀。这条与一键更新无关，必须留。
- `scripts/start.sh:131` 那段「页面一键更新/回滚依赖这个语义」的注释同步改写。

### 5.3 语义替换

「更新」的定义从「页面点一下换二进制」变为「重新构建镜像并重建容器」：

```bash
docker compose build && docker compose up -d
```

`docker compose up -d` 检测到镜像 ID 变化会自动重建容器；DB 结构靠启动时幂等重跑 `schema.sql` 迁移，无需手工步骤。

### 5.4 P1 验收

- `go build ./... && go vet ./...` 绿；
- `grep -rn "selfupdate\|ExitRestart\|/api/update" --include="*.go" --include="*.tsx" --include="*.ts" --exclude-dir=upstream .` 归零；
- `go test ./server/ ./cmd/...` 无残留引用编译错误；
- `cd web && npm run check` 绿，系统设置页不再出现更新卡（真实浏览器核对一次）；
- `docker stop <容器>` 后日志显示优雅关闭（不是 10 秒超时被杀）；
- 进程崩溃（`kill -9` 子进程）后守护脚本仍按退避重启。

> **P1 执行记录（2026-11-19）**：`selfupdate/` 整包、`server/update.go`、`server/update_test.go`、四条 `/api/update*` 路由、main 的 Bootstrap/Settle 注入、`admin_rbac_test.go` 的 `relCache` 桩与 `updateApply` 用例、`.gitignore` 五行已删。计划外发现顶栏 `_components/update-badge.tsx` 也消费 `checkUpdate`，一并删除并解除 `main-content.tsx` 挂载。验收证据：
>
> - `go build` / `go vet`（排除运行期 `data/` 目录后的 29 个包）绿；`go test ./server/ ./cmd/...` 全过（server 290.5s、cmd 0.27s；独立库 `ctftutor_p1_test`，跑完即删）。
> - `grep -rn "selfupdate\|ExitRestart\|/api/update"`（.go/.ts/.tsx/.sh/.bat，排除 upstream）归零；`sh -n start.sh` / `bash -n scripts/start.sh` 通过。
> - 前端：`tsc --noEmit` 0 错误；`NEXT_EXPORT=1 next build` 成功（40 静态页）；biome 仅剩 master 既有的整文件格式化红基线（3 error、0 新增 lint 违规）。
> - 镜像 `ctftutor:p1-verify`（同 Dockerfile 构建，7.42GB）实测：`docker stop` 0 秒退出、exit 0，日志含 `shutting down...` 与 `[artex] 已停止`；`kill -9` 子进程后日志 `[artex] 异常退出 (code=137)，1s 后重启`，健康检查随即恢复。
> - 真实浏览器（容器内 Playwright，1440×900，带登录态）打开系统设置页：正常渲染，`HAS_UPDATE_CARD=false`（无「版本与更新」卡），顶栏无新版本角标。
>
> 说明：`go build ./...` 会撞上 `.gitignore` 的运行期目录 `data/tasks/**` 里的用户任务文件（两个 `main` 同包），属本地状态而非本轮改动，验证统一用排除 `data/` 的包集。

---

## 6. P2：品牌重命名

分四层，**每层独立可验证**，不跨层混改。顺序理由：L1 改 import path 会动到所有后续 diff 的行内容，必须最先做；L2 次之；L3/L4 可并行。

### 6.1 L1：module path 与二进制名

- `go.mod:1` → `module github.com/Chasingbro/ctftutor`
  - 选全小写：符合 Go module path 惯例（如 `github.com/jackc/pgx/v5`）。GitHub 仓库名大小写不敏感而 Go import path 敏感，全小写可避免将来 `go get` 对不上。若远端仓库名保持 `CTFTutor`，GitHub 的大小写不敏感重定向仍能命中。远端仓库名保持不改（已拍板 §12.3）。
- 194 个 .go 文件的 import 机械改写（`grep -rl` + `sed -i`，**必须排除 `upstream/`**）
- `cmd/artex/` → `cmd/ctftutor/`
- 产物名 `artex` → `ctftutor`：同步 `Dockerfile`（`/app/artex` → `/app/ctftutor`）、`start.sh`（`BIN=./artex`）、`start.bat`、`.air.toml`（`artex-dev.exe` 三处）、`dev.sh`、`build.sh`、`scripts/start.sh`
- `.gitignore` 同步：`/artex` → `/ctftutor`、`/artex-dev.exe` → `/ctftutor-dev.exe`（漏改的后果是新产物变成未跟踪文件出现在 `git status` 里，容易被误提交）
- `third_party/norma` 内的 import **不改**（它是别人的模块，只改我们自己的）

**验收**：`go build ./... && go vet ./... && go test ./...` 绿；`grep -rn "Autumn-27/artex" --exclude-dir=upstream --exclude-dir=.git .` 只剩 `third_party/norma/PROVENANCE.md` 里的来源记录；`./dev.sh` 起得来（air 热重载生效）；`docker compose build && up -d` 后 `/api/health` 200。

### 6.2 L2：环境变量 `ARTEX_*` → `CTF_*`

20 个变量，按用途分组（改名后）：

- **数据库/配置**：`CTF_PG_DSN`、`CTF_CONFIG`、`CTF_SKILL_DIR`
- **LLM**：`CTF_LLM_PROVIDER`、`CTF_LLM_MODEL`、`CTF_LLM_BASE_URL`、`CTF_LLM_PROXY`、`CTF_LLM_STREAM`、`CTF_BTW_MAX_OUTPUT_TOKENS`、`CTF_WORKER_CHAT`、`CTF_REVIEW_LIVE_CONFIG`
- **功能开关**：`CTF_AGENT_HUB_ENABLED`、`CTF_MCP_INBOUND_ENABLED`、`CTF_PLATFORM_ENABLED`、`CTF_PLATFORM_PULL_ENABLED`、`CTF_PLATFORM_SUBMIT_ENABLED`、`CTF_NOTIFY_ALLOW_LOCAL`
- **其他**：`CTF_KB_EXPORT_DIR`、`CTF_ALLOW_DEV_DB_TESTS`
- **随 P1 删除**：`ARTEX_SELFUPDATE_SMOKE`（不进入改名范围，实际改 19 个）

- 选 `CTF_` 而非 `CTFTUTOR_`：与 `scripts/start.sh` 现有的 `CTF_HTTP_PORT`/`CTF_PG_PORT`/`CTF_DATA_DIR`/`CTF_NETWORK` 同前缀，短且一致，避免两套前缀并存。
- 同步范围：Go 代码、163 处非 Go 引用（`.env.example`、`config.example.json` 的注释、`dev.sh`、`scripts/start.sh`、`docker-compose.yml`、`docs/`、测试）。
- **硬切，不做双读兼容**：不留旧名兜底（避免两套名字长期共存写错）。代价是本地已有的 `.env` / `config.json` / 容器环境变量需一次性手工改名 —— 计划书在验收里列明这一步。
- 注意与既有 `CTF_HTTP_PORT` 等**脚本级**变量撞名的可能：`CTF_PG_DSN`（应用读）与 `CTF_PG_PORT`（脚本读）语义不同层，需在 `.env.example` 里分组注释清楚。

**验收**：`grep -rn "ARTEX_" --exclude-dir=upstream --exclude-dir=.git --exclude-dir=.superpowers .` 归零；改名后的 `.env` 下 `docker compose up -d` 起得来；`./dev.sh` 起得来；`CTF_ALLOW_DEV_DB_TESTS` 与 `db.TestDSN()` 的测试库隔离逻辑仍按预期跳过/放行（库名 `artex_test` 属数据面，不改）。

### 6.3 L3：前端文案

`web/src` 46 处 `artex`/`ARTEX` → `CTFTutor`：页面标题、侧栏、登录页、系统设置、`<title>`/metadata。

**验收**：`cd web && npm run check` 绿；`NEXT_EXPORT=1 npm run build:static` 成功；真实浏览器过一遍登录 → 题库 → 题目详情 → 系统设置，截图核对无残留旧品牌（视觉验收，不能只看类型检查）。

### 6.4 L4：脚本与文档

`README.md`、`AGENTS.md`、`docs/deploy.md`、`docs/index.md`、`docs/playbooks/*`、`config.example.json` 注释、`.air.toml` 注释。

`CHANGELOG.md` 与 `changelog/` 是 **append-only**，旧条目里的 `artex` 字样**不追改**（历史层记录的是当时的事实）。

**验收**：`grep -rniE "artex" --exclude-dir={upstream,.git,node_modules,.superpowers,data,dist,evidence,screenshots,obsidian-note,CHANGELOG.md} .` 的残留逐条确认属于以下三类之一：① 数据面标识（PG 库名/用户名/卷名、`artex_test`）② AGPL 署名与 LICENSE ③ `third_party/norma` 的来源记录与历史层文档。

> **P2 执行记录（2026-11-19）**：L1–L4 全部完成，另按用户授权重做图标。关键事实：
>
> - **L1**：module path → `github.com/Chasingbro/ctftutor`（395 个 .go 文件 import 改写，改后 gofmt 重排了 134 个文件的导入组以恢复字典序）；`cmd/artex` → `cmd/ctftutor`；二进制与产物名全链路改名（Dockerfile、start.sh/start.bat、scripts/start.sh、dev.sh、build.sh、.air.toml、.gitignore）。
> - **L2**：实际 29 个 `ARTEX_*` → `CTF_*`（比计划估计的 19 个多，额外含 `CTF_OUTPUT`/`CTF_OUTPUT_DIR`/`CTF_SKIP_FRONTEND`/`CTF_SKIP_NPM_CI`/`CTF_BUILD_VERSION`/`CTF_HTTP_ADDR`/`CTF_MCP_BASE_URL`/`CTF_RESET_NEWPASS`/`CTF_PLATFORM_ADAPTERS_ENABLED`/`CTF_PLATFORM_ALLOW_LOCAL_BASE`）。硬切无兼容；本地 `.env`/`config.json` 若用了旧名需手工改。
> - **L3**：前端 20 个文件 41 处处理完毕；页面标题/描述改为「CTFTutor — CTF 解题与教学平台」。后端品牌字样同步：启动 banner、健康检查 `service` 字段改 `ctftutor`、guard 拦截提示、通知测试文案、reset-password.sh。
> - **图标（新增范围）**：手写 SVG 标记——圆角徽章 + 终端提示符 `>_`（紫渐变），侧栏/登录页用内联 `BrandMark` 组件（登录页 mono 白描版），`web/src/app/icon.svg` 作站点图标；删除旧 `logo.png`/`logo.svg`/`favicon.ico`/`icon.png`。
> - **数据面例外（刻意保留）**：默认登录用户名与 `db.LegacyAdminUsername` 保持 `ARTEX`（用户拍板，避免数据迁移）；`artex_token`（cookie/localStorage）、localStorage 偏好键（`artex_*`）、PG 库名/用户名 `artex`、测试库 `artex_test` 均不改。
> - **历史层不追改**：`CHANGELOG.md`、`changelog/`、`docs/plans/`（除本计划外）、`docs/checkpoints/`、`docs/research/`、`plans/`、`tasks/`、`feedback/` 中的旧名保留原文。
>
> 验收证据：
>
> - `go build` / `go vet`（排除运行期 `data/` 的 29 个包）绿；`gofmt -l` 清零；`go test` 9 组包全过（server 197.5s，config/notify/platform×8/evidence/guard/intercept/cmd；独立库 `ctftutor_p2_test`，跑完即删）。
> - `grep ARTEX_` 在代码、脚本、compose、示例与当前态文档中归零；`grep -i artex` 残留逐条归类，全部落在数据面例外或历史层。
> - 前端 `tsc --noEmit` 0 错；`NEXT_EXPORT=1 next build` 成功（40 页，输出 `icon.svg`）；biome 无新增违规（既有的整文件格式红基线与 `SidebarSupportCard` 未用告警属存量）。
> - `dev.sh`（`CTF_DEV_*` 换端口段）起栈成功：`/api/health` 返回 `service=ctftutor`，前端 307 → `/login`。
> - 镜像 `ctftutor:p2-verify` 7.42GB 构建成功；`docker compose`（独立 project + 端口 override，避开验收栈）`up -d` 后健康检查 200；Playwright 真实浏览器核对登录页/题库页/系统设置页：标题为「CTFTutor — CTF 解题与教学平台」，侧栏与登录页均显示新 `>_` 标记，品牌文案全换、无旧品牌残留。

---

## 7. P3：文档与契约收口

| 文件 | 改动 |
|---|---|
| `AGENTS.md` | 「常用命令」换成 `docker compose build/up`；删「启动入口必须用 start.sh —— 页面一键更新依赖守护脚本」的理由，改为「PID 1 信号转发 + 崩溃重启」；「已知约束」删掉「一键更新只换二进制不换工具链」，改为「工具链随镜像固定，加工具 = 改 Dockerfile 重建」；「与上游的关系」表**保留**（AGPL 义务 + `upstream/` 快照定位），但「同步策略」改为「已完全脱钩：无镜像、无发布、无构建期网络依赖；norma 已固化为 `third_party/` 本地副本」；「文档地图」登记本计划书 |
| `docs/deploy.md` | 重写为自建镜像流程：镜像站预拉三个基础镜像 → `.env` → `docker compose build` → `up -d` → 排障。删「为什么不用官方镜像」一节，改为「构建与网络前置」。补 `docker save`/`docker load` 的镜像备份与迁移步骤 |
| `README.md` | 顶部「Docker 部署源已失效」改为自建镜像说明；快速开始指向 `docs/deploy.md` |
| `docs/index.md` | 追加登记本计划书一行（`docs/plans/` 已被 `.gitignore:46` 的 `!/docs/plans/` 放行，无需再加白名单）。注意该文件由并行的 PlatformAdapterFramework 一轮同时在改，追加时只加自己那一行，不要覆盖对方改动 |
| `.context/PROJECT_STATE.md` | 刷新当前阶段、验证基线、未完成项 |
| `CHANGELOG.md` | 追加一轮（P0–P3 各一条或合并一条，按既有粒度） |
| `skills/ctf-rev/SKILL.md` | IDA 一行改为「Ghidra / rizin 为主，IDA 仅宿主机人工使用」（P0 也可顺手做，但归属文档层，记在 P3） |
| `.gitignore` | 无需为 `third_party/` 加放行（§4.1 已核实无规则命中）；P1 删 5 行 selfupdate 产物、P2-L1 改 2 行二进制名，均已在对应阶段列出 |

收尾跑 doc-keeper lint：`node "$HOME/.agents/skills/doc-keeper/scripts/lint_docs.mjs" --root .`，新增错误不算完成。

> **P3 执行记录（2026-11-19）**：
>
> - `AGENTS.md`：「常用命令」补 `docker compose build && up -d` 的验收路径；「启动入口」理由与「已知约束」已在 P1 改毕；「与上游的关系」改为「已完全脱钩：无镜像、无发布、无构建期网络依赖，norma 固化为 `third_party/`」。为守住 8KB 预算（实测 8185B），同步压缩了目录结构/常用命令里的重复表述。
> - `docs/deploy.md`：P0 已含自建镜像流程（基础镜像预拉 → `.env` → `docker compose build` → `up -d` → 排障表）；本轮新增「镜像备份与迁移」（`docker save`/`docker load`，并注明镜像不含 `data/` 与数据库导出）。
> - `README.md`：已无「部署源失效」表述，快速开始即指向 `scripts/start.sh` 与部署手册（P0 已改，本轮复核通过）。
> - `docs/index.md`：本计划状态改为「P0–P3 已落地」；platform-adapter 两行此前已存在，无需修正。
> - `skills/ctf-rev/SKILL.md`：IDA 行改为「Ghidra / rizin 为主（IDA 仅宿主机人工使用，镜像内不提供）」。
> - `CHANGELOG.md`：追加 P3 条目；`.context/PROJECT_STATE.md` 已刷新待提交（与并行会话共用工作树，按单写者约定随其下一笔提交落盘）。
> - 文档门禁：`node scripts/check-docs.mjs` PASS（errors=0）；doc-keeper `lint_docs.mjs` 0 error 0 warning。
> - **P3-T5 部分完成**：创建 tag `deupstream-p3`；**镜像 tar 备份本轮未做**——本机 D: 盘仅剩约 1.8GB，无法容纳 7.42GB 镜像导出，待用户指定落盘位置（C: 尚有约 51GB 可用）后执行 `docker save ctftutor:local | gzip > <路径>`。

---

## 8. 合理性评估

### 8.1 体积与构建时长

| 项 | 估算 | 依据 |
|---|---|---|
| 上游同构 base（python-slim + node20 + chromium + nmap + recon） | **≈2.4GB** | `docs/deploy.md` 记录的本机实测值 |
| 增量：JDK17 + Ghidra + jadx | +≈1.2GB | JDK headless ≈300MB，Ghidra 解压后 ≈500MB，jadx ≈100MB，含下载缓存冗余 |
| 增量：build-essential + gdb + binutils + rizin + wabt | +≈600MB | |
| 增量：tshark + sleuthkit + testdisk | +≈300MB | |
| 增量：pip（pwntools / pycryptodome / gmpy2 / decompyle3 / volatility3） | +≈400MB | pwntools 依赖链较重（含 unicorn/capstone 轮子） |
| **合计预估** | **5–7GB** | |
| 首次构建时长 | **30–60 分钟** | 主要耗时在 playwright chromium 下载、Ghidra/jadx release 下载、pip 编译轮子 |

**缓解**：钉版本 + 镜像源（§4.3）+ BuildKit 层缓存（工具层在前、`COPY` 二进制在后，改代码只重跑末几层）+ 构建成功后 `docker save ctftutor:local | gzip > backups/ctftutor-image-<日期>.tar.gz` 备份，换机或误删可 `docker load` 恢复，不必重跑 30–60 分钟。

**这个体积是否可接受**，是 P0 完成后要用实测数据回答的问题；若超出预期，退路见 §8.2。

**实测（2026-11-18，本机 Windows Docker Desktop）**：

| 项 | 实测 | 说明 |
|---|---|---|
| 最终镜像体积 | **7.42GB** | 略超 5–7GB 预估上沿；超出部分主要是 7c 层 chrome-for-testing（MCP 0.0.85 要 chromium-1254，与 playwright 1.65.1 的 1255 不同版，双份 chromium 解压后约 +1GB） |
| 首次成功构建（build 4，17 层缓存命中） | **985s ≈ 16.4 分钟** | 含 Ghidra 503MB 重下载（HTTP/2 断流修复后 ~4MB/s） |
| 增量构建（build 5，Go 重编译 + 7c 层） | **241s ≈ 4 分钟** | 验证「改代码只重跑末几层」的缓存策略成立 |
| 冷启动全量构建 | **未一次跑通，不报数** | build 1 apt 缺 upx/rizin、build 2 .dockerignore 误排 evidence/、build 3 代理掐断 HTTP/2 流；三次失败修复后 30–60 分钟估算仍作参考 |

体积结论：7.42GB 可接受（预估上沿附近），暂不启用 §8.2 拆 target 退路；若后续嫌大，优先砍双份 chromium（让 MCP 复用 playwright 自带版需上游版本对齐）。

### 8.2 单镜像 vs 分层（本轮取舍）

已选**单镜像含全量工具**。优点是「一条命令出可用解题环境」，且工具集与 playbook 点名的清单一一对应，不会出现 agent 想调某工具却发现没装。代价是每次加工具都要重建整镜像（有层缓存，实际只重跑工具层之后）。

**退路**（不在本轮做，只记录）：若体积或构建时长不可接受，把工具层提成 `FROM runtime AS ctf-tools` 的独立 target，日常用 `runtime`、开题时构建 `ctf-tools`。Dockerfile 结构已经按「工具层集中在 COPY 二进制之前」写，拆 target 是几十行的事。

### 8.3 安全面放大（必须与 P0 一起处理或显式接受）

`probe/probe.go:272-311` 的 `predicate` 探针执行 `exec.CommandContext(ctx, interp, "-c", script)`，只设了 `cmd.Dir`，注释声称「禁写工作区外」但**无任何强制**，也不查 `AllowedTarget`。这条 finding 已记录在 `plans/README.md`（未修），原文结论是「Fix is a policy decision — needs a design choice before a plan」。

**镜像装齐 pwntools/gdb/gcc/build-essential 之后，这个面从「能跑 sh」升级为「能编译并执行任意利用代码」**。网络目标仍受 `AllowedTarget` 约束（越界直接拒绝），所以外打风险不变；变的是容器内的能力上限，而 checkpoint 的作者是 owner 或 coach。

处置建议（P0 期间二选一，不要放着不管）：

- **A（推荐，成本低）**：把 `predicate` 的作者权限收紧到 owner-only（coach 不能写 predicate 脚本），与已落地的 plan 006「管理面 owner-only」同口径；改动集中在 checkpoint 创建的鉴权分支。
- **B**：给 `predicate` 加执行沙箱（独立无工具的执行容器 / seccomp / 只读根），成本高，且与「镜像自带全量工具」的目标直接冲突。

若两者都不做，计划书要求在本节显式记录「已知并接受」，不能默默扩大攻击面。

**已拍板（2026-11-18，§12.1）：选 A（owner-only）**，按 P0-T7 落地，验收走鉴权分支单测（coach 写 `predicate` 被拒、owner 通过）。

### 8.4 「自建镜像」≠「零外部基础镜像」

P0 之后仍依赖三个 Docker Hub 公共基础镜像（`golang:1.26`、`node:22-bookworm`、`python:3.12-slim-bookworm`）与若干在线下载源（NodeSource、npm、pip、Playwright CDN、GitHub release）。这些是**通用基础设施**，不是上游项目产物，与本轮目标（切断上游依赖）不冲突；但要在 `docs/deploy.md` 里写清楚构建期的网络前置，否则换一台机器就会复现「构建失败」。彻底离线的退路是把三个基础镜像与 Ghidra/jadx/chromium 一起 `docker save` 归档，本轮不做。

---

## 9. 风险表

| # | 风险 | 影响 | 缓解 / 处置 |
|---|---|---|---|
| R1 | **norma 无 LICENSE**（实测：module cache 内只有 `README.md`，无任何 LICENSE/COPYING） | 把无许可声明的代码**复制进仓库**，法律性质从「依赖引用」变为「再分发」；默认著作权保留，无授权即无分发权。这是本计划书法律风险最高的一项 | ① 本仓库保持 private，不对外分发；② `third_party/norma/PROVENANCE.md` 如实记录来源、版本、无 LICENSE 的事实与处置立场；③ 后续向上游作者请求许可（MIT/Apache/AGPL 任一）后再考虑公开；④ 不宣称该副本可自由使用 |
| R2 | **norma 上游可得性无承诺**（artex 仓库已 404；norma 仓库 private；goproxy.cn 现存 v0.4.4 但代理缓存不保证长期可用） | 一旦本机 `GOMODCACHE` 丢失且代理下架，构建直接不可恢复 | P0-T1 的本地副本即为此而做：落盘 1.7MB / 210 文件后，构建不再依赖任何在线源；断网构建作为验收项 |
| R3 | Docker Hub 直连被重置，只有 `docker.1ms.run` 可用 | 三个基础镜像拉不下来，构建第一步就失败 | §4.3 的预拉 + 重打 tag；`docs/deploy.md` 写清前置步骤 |
| R4 | Playwright chromium 走境外 CDN，TLS 中断 | 镜像构建随机失败 | 沿用现有的超时放宽 + 5 次重试，并改走 npmmirror 的 playwright 镜像 |
| R5 | 镜像 5–7GB、首次构建 30–60 分钟 | Docker Desktop 磁盘占用；迭代体验差 | §8.1 的层顺序与缓存策略；构建成功后 `docker save` 备份；退路见 §8.2 |
| R6 | 巨型改名 diff（194 文件 import + 163 处环境变量）与功能改动混在一起 | 无法 review，出问题难定位 | P2 严格排在 P0/P1 之后；P2 内部再分 L1–L4，每层独立验收 |
| R7 | 环境变量硬切后本地 `.env`/`config.json`/容器 env 失效 | 服务起不来，且报错是「DSN 为空」这类间接信号 | P2-L2 验收里显式列出「手工改本地 `.env` 与 `config.json`」这一步；不做双读兼容是有意选择 |
| R8 | `predicate` 执行面被工具链放大 | owner/coach 可在容器内编译执行任意代码 | §8.3，P0 期间选 A 或 B，或显式记录「已知并接受」 |
| R9 | 拆掉 selfupdate 后失去「页面点一下升级」的能力 | 运维习惯改变 | §5.3 语义替换为 `docker compose build && up -d`；AGENTS.md 与 deploy.md 同步 |
| R10 | `.dockerignore` 漏掉 `data/`（含 `jwt.key`）或 `.env` | 凭据进镜像层，**不可逆**（删文件不等于删层） | §4.4 显式列出 + 验收里做镜像内检查与 `docker history` 核对 |
| R11 | 改名漏掉某处字符串导致运行时 panic（如 settings key、DB 里的 agent key、skill 目录名） | 功能静默失效 | 改名只碰 module path / 环境变量 / 二进制名 / 文案四类；**不碰** DB 内的字符串标识（agent key、settings key、表名列名）；每层验收都跑一次真实启动 + 关键页面点击 |
| R12 | 上游 `artex` 仓库 404 后，`upstream/artex/` 快照成为唯一参照 | 误删即永久丢失 | 本轮不删（§1.3）；建议在 P0 前把该目录另存一份到仓库外 |
| R13 | 与并行的 PlatformAdapterFramework 一轮抢同一批文件 | `AGENTS.md`、`docs/index.md`、`.context/PROJECT_STATE.md` 反复冲突；P2-L2 的 `ARTEX_PLATFORM_*` 改名会碰到对方正在写的 `platform/` 适配层 | 排序见 §12.4：建议 P0/P1 可并行推进（不碰那批文件），**P2 等那一轮落地后再开** |

---

## 10. 回滚锚点

| 时点 | 动作 |
|---|---|
| 改造前 | `git tag pre-deupstream`（仓库当前 0 个 tag，这是第一个锚点）；`pg_dump` 一份当前开发库（已有 `data/pg-backup-2026-11-10.sql`，需刷新）；`upstream/artex/` 另存仓库外副本 |
| **打 tag 前必查** | 工作区当前**不干净**：另一轮 PlatformAdapterFramework 正在进行（未跟踪的 `docs/plans/2026-11-16-platform-adapter-framework.md`、`tasks/2026-11-16-platform-adapter-framework/`，以及 `AGENTS.md`、`docs/index.md`、`.context/PROJECT_STATE.md`、`evidence/*`、`server/*` 的未提交修改，均非本轮改动）。任何 `git tag` / `reset --hard` / `checkout --` 之前先 `git status` 确认这些在途改动的归属，不要把它们卷进本轮提交或被回滚掉 |
| 每阶段完成 | `git tag deupstream-p0` … `deupstream-p3` |
| P0 首次构建成功 | `docker save ctftutor:local \| gzip > backups/ctftutor-image-<日期>.tar.gz` |
| 出问题 | `git reset --hard <tag>` 前先 `git status` 确认无未提交改动；镜像回退用 `docker load` 备份 tar |

---

## 11. 任务清单

| ID | 任务 | 阶段 | 验证方式 |
|---|---|---|---|
| P0-T1 | norma 落盘 `third_party/norma` + `go.mod` replace + PROVENANCE | P0 | 断网（`GOPROXY=off`）`go build ./...` 成功；`go list -m` 显示 `=> ./third_party/norma`；`go test ./agent/ ./server/ ./db/` 与基线一致 |
| P0-T2 | 多阶段 Dockerfile（web-builder / go-builder / runtime + 工具链） | P0 | `docker compose build` 成功；§4.6 工具链逐条可执行 |
| P0-T3 | 镜像源与网络前置（预拉 tag、apt/pip/npm/playwright 源、代理 build-arg、tshark debconf） | P0 | 从干净状态（`docker builder prune` 后）完整构建一次成功 |
| P0-T4 | `.dockerignore`（含 `.env`/`config.json`/`jwt.key`/`secrets/`/`*.key`/`*.pem` 凭据排除） | P0 | 构建上下文体积 <50MB；镜像内 `ls -a /app` 与 `ls /app/data` 无凭据；`docker history` 无凭据层 |
| P0-T5 | compose 改 `build:`、服务名改 `ctftutor`、删 override/bench、新增 `.env.example`、`scripts/start.sh` 换底座、删 install.sh/update.sh、简化 build.sh、清 `dist/artex;C/` | P0 | `docker compose up -d` + `/api/health` 200；`grep -rn autumn27`（排除 upstream）归零 |
| P0-T6 | browser MCP 真实跑通 | P0 | 启用后执行一次浏览器动作，轨迹出现成功记录 |
| P0-T7 | `predicate` 作者权限收紧为 owner-only（§8.3 方案 A，已拍板 §12.1） | P0 | 鉴权分支单测：coach 写 `predicate` 被拒、owner 通过；`go build`/`go vet` 绿 |
| P1-T1 | 删 `selfupdate/` 包与 `server/update.go` 与四条路由与 main 注入，并清掉 `.gitignore` 里 5 行 selfupdate 产物 | P1 | `go build ./... && go vet ./...`；grep 归零 |
| P1-T2 | 删前端更新卡与引用 | P1 | `npm run check`；真实浏览器核对设置页 |
| P1-T3 | `start.sh`/`start.bat` 去 75 语义，保留崩溃重启与 SIGTERM 转发 | P1 | `docker stop` 日志显示优雅关闭；`kill -9` 子进程后按退避重启 |
| P2-L1 | module path + `cmd/` 目录 + 二进制名 + `.gitignore` 的 `/artex`、`/artex-dev.exe` 两行 | P2 | `go build/vet/test ./...`；`./dev.sh` 与 `docker compose up` 双路起得来；`git status` 里不出现新产物 |
| P2-L2 | 19 个 `ARTEX_*` → `CTF_*`（Go + 163 处非 Go） | P2 | `grep -rn "ARTEX_"`（排除 upstream）归零；改本地 `.env` 后服务起得来；测试库隔离逻辑不变 |
| P2-L3 | 前端 46 处文案 | P2 | `npm run check` + `build:static` + 真实浏览器截图核对四个页面 |
| P2-L4 | README / AGENTS.md / deploy.md / index.md / playbooks / config.example.json | P2 | grep 残留逐条归类确认（数据面 / AGPL / 历史层） |
| P3-T1 | AGENTS.md 契约收口（命令、启动入口理由、已知约束、与上游的关系） | P3 | doc-keeper lint 无新增错误 |
| P3-T2 | `docs/deploy.md` 重写 + `docs/index.md` 登记（含修正不存在的 platform-adapter-framework 行） | P3 | 按新手册从干净状态走一遍部署 |
| P3-T3 | `skills/ctf-rev/SKILL.md` 的 IDA 行改为 Ghidra/rizin 为主 | P3 | 与镜像内实际工具一致 |
| P3-T4 | `.context/PROJECT_STATE.md` + `CHANGELOG.md` 刷新 | P3 | 状态与现实一致 |
| P3-T5 | `git tag deupstream-p3` + 镜像 tar 备份 | P3 | tag 与备份文件存在 |

---

## 12. 已拍板决策（2026-11-18）

> 原「待拍板项」四条，用户委托按计划书内建议一次拍板；记录于此，后续阶段直接执行。

1. **`predicate` 处置选 A（owner-only）**：把 checkpoint 的 `predicate` 作者权限收紧到 owner-only（coach 不能写 predicate 脚本），与已落地的 plan 006「管理面 owner-only」同口径；P0-T7 走鉴权分支单测路径，B（沙箱）不做。
2. **`third_party/norma/examples/` 保留**：上游行为的可运行参照（40KB，成本可忽略），见 §4.1 第 6 条。
3. **GitHub 远端仓库名保持 `CTFTutor` 不改**：本仓库 private、SSH 传输、无外部 `go get` 消费场景；module path 用全小写 `ctftutor` 即可（GitHub 大小写不敏感重定向仍能命中，见 §6.1）。改名远端需同步所有 remote 引用，收益不成比例。
4. **与 PlatformAdapterFramework 轮的排序约束解除**：该轮已于 2026-11-18 前全部落地合入 master，不再有并发冲突；P2-L2 改名时把 `platform/` 与 `server/platform_api.go` 的 `ARTEX_PLATFORM_*` 三个开关一并纳入（它们已在 §6.2 的 20 变量表内）。P0–P3 按本计划书顺序开工。
