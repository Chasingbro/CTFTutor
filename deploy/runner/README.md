# 隔离评测 runner（本机受控实验版）

发布身份由清单定义：`scripts/build-runner-release.sh` 一次构出应用、runner 与两个出口组件，
写出 `dist/runner-release/manifest-<源码短 SHA>.json`；验收栈只运行清单里登记的镜像。
本文件是部署细节的唯一 owner；发布要求见
[runner 发布验收计划](../../docs/plans/2026-11-19-1720-feat-runner-release-acceptance-plan.md)，
部署总览见 [docs/deploy.md](../../docs/deploy.md)，本次验收的证据摘要见 U6 收尾时的 checkpoint。

**边界**：这是本机受控实验版，CLI 是受信任执行主体。编排层限制的是越界面
（不挂 docker socket、不挂开发数据、出口默认拒绝、DB 与出口不发布宿主端口），
不承诺同容器内的 CLI 读不到后端环境。见计划书 R1。

## 1. 构建

```bash
scripts/build-runner-release.sh                        # 应用 → runner → egress 代理 → 模型转发 → 清单
scripts/build-runner-release.sh --dry-run              # 只打印将要执行的构建，不构建、不写清单
scripts/build-runner-release.sh --skip-app --app-image ctftutor:<sha>
```

- 唯一入口就是这个脚本；单步 `docker build` 只用于排障，产物不带清单身份。
- `--skip-app` 复用已构建的应用镜像，但必须同时满足：标签后缀等于本次源码短 SHA
  （脏工作区带 `-dirty`），且镜像标签 `org.opencontainers.image.revision` 等于 HEAD
  完整提交。任一不符以退出码 3 中止，不会静默换成别的底座。
- runner 底座只能来自应用镜像（`ARG APP_IMAGE` 无默认值，缺失即构建失败）；
  `Dockerfile.from-app` 已淘汰，不要恢复同名旧镜像自举的做法。
- 客户端版本用 `CLAUDE_CODE_VERSION` / `PI_CLI_VERSION` 覆盖，必须是确切 semver，
  不接受 `latest`。
- 工作区有未提交改动时短 SHA 带 `-dirty`，标签与清单文件名同步带上，不覆盖干净产物。

清单字段（schema `ctftutor-runner-release/v1`，只记身份与版本，不含凭据）：

| 字段 | 含义 |
|---|---|
| `release` | `local-controlled-experimental`（本机受控实验版标记） |
| `source` | 短 SHA、完整提交、`dirty` 标记、`ver` |
| `platform` | 构建目标平台，当前 `linux/amd64` |
| `buildArgs` | `VER`、`GIT_SHA`、`CLAUDE_CODE_VERSION`、`PI_CLI_VERSION` |
| `images.app/runner/egressProxy/modelForward` | 每个镜像的 `tag`、`id`、`repoDigests` |
| `clients` | 容器内实测的 `node` / `claude` / `pi` 版本 |
| `compose` | 编排文件路径与结构摘要（摘要剔除镜像名、发布端口与含密环境变量） |

### 校验

```bash
node scripts/check-runner-release.mjs --manifest dist/runner-release/manifest-<sha>.json
node scripts/verify-runner-release.mjs --manifest dist/runner-release/manifest-<sha>.json
node scripts/verify-runner-release.mjs --no-images      # 只核对清单、源码与编排摘要，不 inspect/运行镜像
```

`check-runner-release.mjs` 是静态门禁（构建输入、固定 CLI 版本、编排隔离、清单自洽）；
`verify-runner-release.mjs` 把清单对到本机实物：

- 清单提交须是 HEAD 或 HEAD 的祖先，且之后的提交不得改动构建输入
  （`Dockerfile`、Go 源码、`web/`、`skills/`、`third_party/`、`deploy/runner/` 等；
  文档、任务卡与 `scripts/` 不计入）。已跟踪文件有未提交构建输入改动即 FAIL。
- 四镜像在本地存在，ID 与标签都与清单一致。
- 编排摘要与本机 `docker compose config` 的结构摘要一致。
- runner 内 `node` / `claude` / `pi` 版本与 `clients` 一致；`pi` 经
  `/usr/local/bin/pi` 符号链接解析，链接被破坏即失败。
- 旧标签 `ctftutor:local`、`ctftutor-runner:local` 等若与清单镜像同 ID，说明
  旧恢复点已被覆盖，报 FAIL；不存在则记 SKIP。

隔离网络与最小配置复制的正反向 smoke 另由 `scripts/verify-runner-network.mjs`（加 `--live`
才起本机监听器）和 `scripts/verify-runner-credentials.mjs`（只用替身配置与 `node:22-bookworm`）执行，
两者都不请求第三方、不读取真实凭据。

## 2. 启动与停止

验收栈自包含：project 名 `ctftutor-runner-acceptance`，自己的库、卷、网络与配置源，
与主 `docker-compose.yml` 无关，不能当 overlay 使用。镜像身份必须来自清单。

| 变量 | 必填 | 作用 |
|---|---|---|
| `CTF_RUNNER_IMAGE` | 是 | 清单 `images.runner.tag` |
| `CTF_EGRESS_IMAGE` | 是 | 清单 `images.egressProxy.tag` |
| `CTF_MODEL_FORWARD_IMAGE` | 是 | 清单 `images.modelForward.tag` |
| `CTF_RUNNER_DB_PASSWORD` | 是 | 验收库口令；只进 DB 与 runner 的 DSN，不写清单 |
| `CTF_CLIENT_CONFIG_DIR` | 否 | 客户端配置只读源，缺省 `deploy/runner/empty-config` |
| `CTF_ALLOW_HOSTS` | 否 | egress 允许列表，`host:port`（可带 `*.` 前缀）逗号分隔；缺省空即全部拒绝 |
| `CTF_MODEL_UPSTREAM_HOST` / `CTF_MODEL_UPSTREAM_PORT` | 否 | forwarder 唯一上游，缺省 `host.docker.internal` / `3425` |
| `CTF_RUNNER_PG_IMAGE` | 否 | 验收库镜像，缺省 `postgres:16-alpine` |
| `CTF_RUNNER_PORT` | 否 | 隧道发布的宿主回环端口，缺省 `9787`（仅隧道命令使用） |

```bash
export CTF_RUNNER_IMAGE=ctftutor-runner:<sha>
export CTF_EGRESS_IMAGE=ctftutor-egress-proxy:<sha>
export CTF_MODEL_FORWARD_IMAGE=ctftutor-model-forward:<sha>
export CTF_RUNNER_DB_PASSWORD='<验收库口令>'
export CTF_ALLOW_HOSTS='<provider 主机>:443'
export CTF_CLIENT_CONFIG_DIR='<只读配置源目录>'
docker compose -f deploy/runner/docker-compose.runner.yml up -d
```

以下命令都要在同一组环境变量下执行（compose 会校验三个镜像变量与口令）。
应用镜像 `CTF_APP_IMAGE` 只是 runner 的构建输入，compose 不读取。

**管理入口**：runner 只挂 internal 网络，Docker 会丢弃这种容器的宿主端口绑定，
所以入口只能经显式本机回环隧道进入：

```bash
docker run -d --rm --name ctftutor-runner-ui --network bridge \
  -p 127.0.0.1:${CTF_RUNNER_PORT:-9787}:8787 node:22-bookworm \
  node -e 'const net=require("node:net");net.createServer(c=>{const u=net.connect(8787,"runner");c.pipe(u);u.pipe(c);c.on("error",()=>u.destroy());u.on("error",()=>c.destroy())}).listen(8787,"0.0.0.0")'
docker network connect ctftutor-runner-acceptance_internal ctftutor-runner-ui
```

健康检查与观察：

```bash
curl -fsS --noproxy '*' http://127.0.0.1:${CTF_RUNNER_PORT:-9787}/api/health   # 期望 {"ok":true}
docker compose -f deploy/runner/docker-compose.runner.yml ps
docker compose -f deploy/runner/docker-compose.runner.yml logs -f runner
```

停止：

```bash
docker rm -f ctftutor-runner-ui
docker compose -f deploy/runner/docker-compose.runner.yml down      # 保留验收库卷 ctftutor-runner-acceptance_pgdata
docker compose -f deploy/runner/docker-compose.runner.yml down -v   # 连验收库一起删，只影响本栈卷
```

栈内不挂 docker socket、开发 `data/` 与 `skills/`；数据库与出口组件不发布宿主端口，
runner 自身不写 `ports`，也不挂 `host-gateway`。模型只能经固定单端口 forwarder 触达。

## 3. 失败分类

| 类别 | 观察点 | 处置 |
|---|---|---|
| 无客户端配置 | 入口日志 `client config: none`；健康页与登录可用 | 真实 Claude/pi 运行会在 CLI 侧因缺登录态失败，属预期拒绝。按授权准备声明文件后重启栈；不要用「能开页面」当客户端就绪 |
| 模型出口不可达 | CLI 的脱敏 stderr 片段指向 connect/timeout；`logs model-forward` 只有启动行 | 核对宿主网关是否在监听、`CTF_MODEL_UPSTREAM_HOST/PORT` 是否指向该单端口；forwarder 必须同时在 internal 与 egress 网 |
| egress 拒绝 | `logs egress-proxy` 的启动行 `allow=...` 与拒绝行 `proxy denied: ...` | 允许列表条目必须带端口且只列 provider 主机；解析到回环/私网/链路本地一律拒绝，不靠放宽网络解决 |
| 挂接/spawn 失败 | runner 日志 `[evaluation] 尝试 N 挂接任务/会话失败`、`尝试 N 启动前检查失败`；会话/尝试终态非 done | 检查任务是否已被取消或批次已截止、验收库可达、`/app/data` 可写；挂接失败不得留下活跃进程 |
| 批次截止 | 批次状态与条目汇总；在途尝试被取消、进程树终止 | `completed` 不等于全部解出，按条目逐项核对候选与裁决；需要续跑时新建批次，不改写旧结果 |

## 4. 临时配置

- 宿主源以只读方式挂到 `/mnt/client-config`（`CTF_CONFIG_SRC`）；入口只处理四个声明文件：
  `claude/settings.json`、`claude/.claude.json`、`pi/agent/auth.json`、`pi/agent/settings.json`。
  不整目录复制，不读历史、扩展与其他客户端状态。
- 未声明文件缺失即跳过；存在但不是普通文件、不可读或非法 JSON 时，入口非零退出并打印
  `client config: <文件> ...`，不会把复制失败当成就绪。
- 副本落 `~/.claude/settings.json`、`~/.claude.json`、`~/.pi/agent/{auth,settings}.json`，
  文件 0600、目录 0700；`CTF_CLAUDE_BASE_URL` 只改写副本里的 `ANTHROPIC_BASE_URL`。
- `CTF_PI_CONFIG_SEED=/home/runner/.pi/agent` 是后端播种会话 pi 登录态的来源目录；
  会话副本在 `/app/data/agent-pi/sess-*`，退出/取消即删，服务启动时再清一次残留。
- 副本位于容器可写层：`docker compose down` 后即消失，`docker restart` 会重跑入口重新复制。
  宿主源不可写（只读挂载），当前任务无法写回。

## 5. 回滚

恢复点 = **一套镜像**（清单里的四个 tag）+ **与之匹配的验收库备份**；不同批次不得混用。
流程（细节以回滚演练结果为准）：

1. 停候选栈，保留当前清单与日志摘要。
2. 选中上一份清单，`docker load` 该套镜像（`docker save` 产物，tag 随镜像恢复）。
3. 在**独立恢复库**导入匹配备份，不复用开发库。
4. 用旧清单身份起栈，`node scripts/verify-runner-release.mjs --no-images` 核对身份与编排摘要。
5. 健康检查与最小运行检查通过后按切换记录执行正式切换（2026-11-19 已切到 `cdec49081bff`，记录见 checkpoint）。

禁止事项：覆盖开发库或共享 `data/`、`skills/`；把旧应用直接挂回新 schema 的同一数据卷
（兼容性未验证）；把 `ctftutor:local` 当作含 solve-run 的回滚证明；用停止容器代替单次运行的取消。

## 6. 已知限制

- 同容器信任域：受信任 CLI 可读运行环境，本方案不作强秘密隔离（计划书 R1）。
- 允许列表需随实际 provider 维护；新增 provider 未放行表现为模型调用失败，不是隔离失效。
- Claude 在 Linux 容器内读不到 Windows 凭据管理器，需 `ANTHROPIC_API_KEY` 或容器内登录态。
- 第三方模型名只会产生 `unrecognized_model` 的 stderr 警告，不影响实际请求。
- Docker Desktop 下不给 internal 网络时 `host.docker.internal` 可直连宿主回环，因此 runner
  只接 internal，宿主模型网关只经 forwarder 单端口。
