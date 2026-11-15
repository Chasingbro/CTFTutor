# CTFTutor 操作契约

基于 **ARTEX** 二次改造的 CTF 解题与教学闭环系统。目标是把 ARTEX 的自主渗透能力重映射为「AI 解题 + 人类选手受指导解题」双模式。

本文件是 agent 每次会话的入口，只放**规则与导航**；细节一律链接。

## 合规边界（硬规则）

**状态：ScopeGuard 已落地（计划书 §9.2）。** 三级划界，全部由代码强制：

| 层级 | 允许的目标 | 代码保障 |
|---|---|---|
| **local** | `127.0.0.1` / `localhost` | 无需声明，`probe.AllowedTarget` 默认放行 |
| **sandbox** | 本地 docker 网段内的靶机 | 需在 `task_scope` 登记 CIDR，由 `port_open` 探针校验 |
| **declared** | 显式登记的远程靶机 | 必须在 `task_scope` 中且经人工确认勾选 |
| **pentest 模式** | 沿用原有边界：仅限本地隔离环境 | `tasks.mode='pentest'` 时不做任何放行 |
| **其他外部目标** | —— | **仍严格禁止** |

技术实现：`probe.AllowedTarget()`（[probe/probe.go](probe/probe.go)）是纯函数内核，
`server.runProbe` 在执行 `port_open` 前把本任务 `task_scope` 注入 `spec.scope`，
越界目标直接拒绝并写日志。**空白名单只放行回环地址**，不会退化成「不限制」。

反模式警告：不要在探针或 traffic 出站路径上绕过 `AllowedTarget`；不要为某个题方便而
把整个网段加进 `task_scope`。

## 文档地图

| 知识类型 | 位置 | 说明 |
|---|---|---|
| 契约 | `AGENTS.md`（本文件） | 规则、命令、导航 |
| **改造计划书** | [CTF-Tutor-计划书.md](CTF-Tutor-计划书.md) | **唯一设计依据**：术语对照、结构对齐、双模式、七项新增、分阶段落地 |
| **CTF 教学模式计划** | [docs/plans/ctf-teaching-mode](docs/plans/2026-11-12-ctf-teaching-mode.md) | 解题轨迹 → 知识提取 → 学习页 → 导出；含 DDL、API、P0–P5 与任务清单 |
| 闭环方法论 | [CTF教学闭环落地路线图.html](CTF教学闭环落地路线图.html) | 上游方法论（五层架构 L0–L4 / P0–P5 / hint ladder / CCI） |
| 上游源码 | [upstream/artex/](upstream/artex/) | ARTEX 快照，只读参考 |
| 上游契约 | [upstream/artex/AGENTS.md](upstream/artex/AGENTS.md) | ARTEX 原始工程规则与事实锚点 |
| 上游架构 | [upstream/artex/README.md](upstream/artex/README.md) | 双图架构、意图生命周期、部署方式 |
| 热状态 | `.context/PROJECT_STATE.md` | 当前阶段与阻塞 |

## 目录结构

仓库根即实现目录（与 `upstream/artex/` 同构）：`db/` `server/` `agent/` `probe/` `score/`
`coach/` `report/` `web/` `skills/`。`upstream/artex/` 仅作 diff 参照。

**关键约定**：`upstream/artex/` 是**只读参考**，不要在其中直接开发。改造代码放在仓库根或新建子目录，通过对比上游理解差异。理由：保留一份干净的上游快照，才能随时 diff 出「我们改了什么」。

## 常用命令

实现代码在仓库根（`upstream/artex/` 只读）。**日常开发走本机 Go + Next dev（热更新）**，
数据库用 `ctftutor-postgres` 容器（`127.0.0.1:5433`）；应用容器 `ctftutor` 已封存。
Docker 版一键脚本保留用于验收/演示，它把 Node 构建、Go 编译、PG 启动、健康检查都封装在容器里：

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

首次启动后访问 `/setup` 设置管理员用户名与密码；之后 `/login` 用该账号登录。
PG 默认映射到宿主机 `127.0.0.1:5433`（避开常被占用的 5432），数据在 docker 卷
`ctftutor-pgdata` 与 `./data`。

日常开发（本机 Go 1.26.3，位于 `C:\Tools\go\bin`）：

```bash
# 本地开发：后端 :9787 + 流量代理 :9788 + 前端 next dev :5174（ARTEX 占 8787/8788/5173）
# 同机第二份副本用 CTF_DEV_HTTP_PORT/CTF_DEV_PROXY_PORT/CTF_DEV_WEB_PORT 换段
# 后端由 air 热重载（保存 .go 自动重编译重启，配置 .air.toml）；前端保存即 HMR
./dev.sh

# 测试（Go）
go test ./...

# 知识包质量对账（pack JSON vs gold；阈值见计划书 §14.2）
node scripts/kb_metrics.mjs --pack <pack.json> --gold <gold.json>

# 前端类型检查与 lint
cd web && npm run check

# 前端静态导出（内嵌进二进制用）
cd web && NEXT_EXPORT=1 npm run build:static

# 单二进制编译（必须先导出前端并拷入 server/webui/dist）
CGO_ENABLED=0 go build -tags embedui -o artex ./cmd/artex

# Docker 部署
docker compose up -d
```

## 改造范围速查

计划书全文是权威；这里只放最容易犯错的四条：

1. **表名与 Go 包名不改**，只在语义层重映射（`companies` → 赛事/题集，`assets` → 题目资产）。理由：存量查询、索引、前端路由零改动，回滚成本最低。
2. **LLM 提议，确定性探针裁决**。flag 与 checkpoint 判定必须走 `probe/`，不得由 LLM 自证。现有 `prove_goal` 降级为辅助信号。
3. **`tasks.mode` 默认 `'pentest'`，不是 `'solve'`**。写错会把所有存量任务误判为 CTF 题。
4. **多用户改造的唯一风险是横向越权**。新增 `tasks.owner_id` 后必须逐接口补过滤，漏一个即数据泄漏。

## 工程规则（继承自 ARTEX）

- **Go 版本**：`go.mod` 声明 `go 1.26.3`，构建镜像用 `golang:1.26`。
- **前端**：Next.js 16 + React 19，静态导出（`output: "export"`）；`_next/` 目录靠 `go:embed all:` 前缀才能内嵌。
- **数据库迁移**：无需手动执行。每次启动幂等重跑 `schema.sql`，即「重启即迁移」。新增表/列一律用 `IF NOT EXISTS` / `ADD COLUMN IF NOT EXISTS`；改 CHECK 约束照抄 [upstream/artex/db/schema.sql:204](upstream/artex/db/schema.sql) 的 `DO $$` 条件重建模式，不要写成裸 ALTER。
- **启动入口**：必须用 `start.sh` / `start.bat`，不要直接跑 `artex` —— 页面「一键更新」依赖守护脚本在退出后重新拉起（退出码 75 = 请求重启）。
- **凭据**：`.env`、`jwt.key`、`config.json` 不得提交或写入文档正文。

## 与上游的关系

| 项 | 说明 |
|---|---|
| 上游项目 | ARTEX，AGPL-3.0 |
| 快照来源 | `D:\_Project\ARTEX`，2026-11-09，源码版（不含构建产物） |
| 上游状态 | 上游已停止维护（作者未发布官方镜像）；本项目是独立演进分支 |
| 许可义务 | 沿用 AGPL-3.0；若对外提供服务，必须公开完整源码（计划书 §9.3） |
| 同步策略 | 无自动同步。上游快照冻结，因上游已停止更新 |

## 文档维护约定

- **单一 owner**：同一事实只写一处。设计细节进计划书，不复制进本文件。
- **本文件体积预算**：≤8KB、单行 ≤400 字。超了就下沉到计划书。
- **`.context/PROJECT_STATE.md`**：开始实现后建立，每轮任务收尾刷新（≤4KB）。
- **决策反馈问卷**：`feedback/`（`YYYY-MM-DD-<主题>.md` 是事实源，同名 `.html` 是填写页）。**会话开工前先扫描该目录**，有 `状态: 待填写` 的问卷就提醒一次；R1–R3 未答的问卷视为复盘门禁未关闭。
- 计划书版本变更时，同步更新本文件的「改造范围速查」——但只放结论，不放论证。

## 已知约束

- 未配置 LLM 时后端 `engine idle`：能登录、看界面，但任务不会真正执行。
- 单二进制内的 Playwright 浏览器、nmap 等工具链随镜像固定；页面「一键更新」只换二进制，不换工具链。CTF 需要的额外工具用 `customtool` 的 `shell` kind 补，或整体升级镜像。
- 上游快照不含 `node_modules`，前端需先 `npm ci`。

## 实现进度与关键落点

设计依据仍是计划书；这里只放「改了什么、在哪」的导航。

| 能力 | 落点 | 说明 |
|---|---|---|
| 多用户 + 三角色 | `db/users.go`、`server/auth.go`、`server/users.go` | JWT subject=userID + role claim；旧单管理员自动迁移为 id=1 的 owner |
| 数据归属过滤 | `server/users.go` 的 `scopeOwnerIDs` / `canAccessTask` | 越权一律 404，避免探测任务是否存在 |
| 确定性探针 | `probe/`（五类探针 + `AllowedTarget`） | 唯一裁决入口；`flag_match` 比哈希不比明文 |
| 评分 CCI | `score/` | 纯函数，同输入必然同输出 |
| 卡点诊断 + SM-2 | `coach/` | 规则先行；LLM 只复核措辞且必须引用 `activity.id` |
| hint ladder 闸门 | `server/hint_gate.go` | 跳级 / 预算耗尽 / L4 未确认均回 409 |
| dry-run | `agent/dryrun.go` + `agent/worker.go` | `mode='coach'` 时执行类工具转模拟，读类与写图类照常 |
| 教练 agent | `db/db.go` 种子 + `agent/promptcatalog.go` | role=`coach`，只绑 `add_hint` / `graph_overview` |
| 知识节点与复习 | `db/kb.go`、`db/kb_seed.go`、`server/review_api.go` | 40 个内置节点、17 条前置边 |
| 知识包管线 | `server/kb_extract.go`、`server/kb_api.go`、`server/kb_export.go`、`scripts/kb_metrics.mjs` | 轨迹→提取→审阅发布→Obsidian/HTML 导出；pack 5–7 已发布，指标门槛见计划书 §14.2 |
| writeup / 复盘 | `report/ctf.go` | 复盘严格一页四格 |
| 两段式导入 | `server/challenge_import.go` | preview 只解析，commit 才写库 |
| 赛道 playbook | `skills/ctf-*/SKILL.md` | 六个赛道，绑定 worker/planner/coach |
| 前端入口 | `web/src/app/(main)/ctf/` | 题库（表格/筛选/排序/删除/导入弹窗）/ 题目详情；复习与选手页已移除，后端 API 保留 |
| 题目设置页 | `web/.../ctf/challenges/detail/page.tsx` | 详情页「题目设置」tab（仅管理者）：元数据、重设 flag（自动同步 `flag_match`）、checkpoint 列表与删除、验证方式；任意任务状态可用 |
| 题目录入与派发 | `server/challenge_card_api.go`、`server/challenge_dispatch.go` | `defer_start` + `POST /tasks/{id}/start`；远程靶机必须 `target_authorized` 并登记精确 host |
| 教练提示生成 | `server/hint_generate.go` | 教练 agent 生成 + hint gate 闸门；输出含 flag 直接拒绝 |
| CTF 权限脱敏 | `server/challenge_redact.go` | 学员看不到 probe 原文 / flag 哈希 / 探针 observed；scope 与附件写操作仅管理者 |
| checkpoint 验证方式 | `server/challenge_card_api.go`、`server/submit_flag.go` | `verify_mode=manual/auto`（仅 solve 允许 auto）；派发或首跑后冻结；auto 给 worker 注入 `submit_flag`，人工提交走 `POST /probes/{id}/run {value}` |
| checkpoint 单条删除 | `server/challenge_api.go` 的 `deleteCheckpoint`、`db/challenges.go` | `DELETE /api/tasks/{id}/checkpoints/{cp}`；同时清该探针历史并回写 `checkpoint_total` |
| 进程内探针工具 | `server/run_probe.go`、`server/task_llm.go` | CTF 任务的 worker 直接调用 `run_probe`（复用 `runCheckpoint`）；指导模式不回显 observed；solver 不再需要读 `jwt.key` |
| LLM 复核通道 | `server/diagnosis_review.go`、`server/users.go` | `POST /api/tasks/{id}/diagnosis/review`；仅 `unknown` 可调用，citation 必须命中轨迹活动 id，输出不落库、不进 CCI |
| CTF2 双向接入 | `platform/`、`server/platform_api.go`、`server/mcp_server.go`、`db/platform*.go` | D2 spec：账号/凭据（PG 密文+主密钥）、7 表对齐账本、提交状态机（人工确认）、入站 5 只读 MCP 工具；开关 `platform.enabled` 等 4 键（settings 直读） |

**验证命令**：`go test ./probe/ ./score/ ./coach/ ./report/ ./db/ ./server/`。数据库相关
测试需要 `ARTEX_PG_DSN`；不可达时自动 skip。**测试必须指向独立库**（本机用容器内的
`artex_test`）：测试 Manager 会认领真实任务，跑在开发库上会接管用户正在跑的题。
测试入口统一走 `db.TestDSN()`，库名不含 `test`/`e2e` 时整体跳过（`ARTEX_ALLOW_DEV_DB_TESTS=1`
可强制放行）。测试库被多次跑污染后个别用例会失败，用全新库重跑即可确认。
