# CTFTutor 操作契约

基于 **ARTEX** 二次改造的 CTF 解题与教学闭环系统。目标是把 ARTEX 的自主渗透能力重映射为「AI 解题 + 人类选手受指导解题」双模式。

本文件是会话入口，只放**规则与导航**；细节用链接。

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
| **改造计划书** | [CTF-Tutor-计划书.md](CTF-Tutor-计划书.md) | 原始总设计；后续设计按明确模块生效，完整 owner 见 docs/index |
| **实施计划集** | [docs/plans/](docs/plans/)（导航见 [docs/index.md](docs/index.md)） | 各模块设计与实施；[解题双模式](docs/plans/2026-11-19-solve-run-dual-mode.md)共用运行机制，当前仅计划 |
| **架构与实现落点** | [docs/architecture.md](docs/architecture.md) | 包职责、能力→落点对照表、验证命令与测试库隔离规则 |
| 部署手册 | [docs/deploy.md](docs/deploy.md) | 本机 Docker 构建、compose 与 `start.sh` 两套栈的差异、排障 |
| 闭环方法论 | [CTF教学闭环落地路线图.html](CTF教学闭环落地路线图.html) | 上游方法论（五层架构 L0–L4 / P0–P5 / hint ladder / CCI） |
| 上游源码 | [upstream/artex/](upstream/artex/) | ARTEX 快照，只读参考 |
| 热状态 | `.context/PROJECT_STATE.md` | 当前阶段与阻塞 |

## 目录结构

仓库根即实现目录：`db/` `server/` `agent/` `probe/` `score/` `coach/` `report/` `web/` `skills/`。
**关键约定**：只在仓库根开发；`upstream/artex/` 只读、仅作 diff 参照。

## 常用命令

实现代码在仓库根。**日常开发走本机 Go + Next dev（热更新）**，
数据库用 `ctftutor-postgres` 容器（`127.0.0.1:5433`）；应用容器 `ctftutor` 已封存：

```bash
# 本地开发：后端 :9787 + 代理 :9788 + 前端 :5174（ARTEX 占 8787/8788/5173）
# 同机第二份副本用 CTF_DEV_HTTP_PORT/CTF_DEV_PROXY_PORT/CTF_DEV_WEB_PORT 换段
# 后端 air 热重载（.air.toml）；前端保存即 HMR
./dev.sh

# 验收/演示：自建镜像 + compose（改代码后重建镜像即更新，DB 靠启动迁移）
docker compose build && docker compose up -d

# 测试见 docs/architecture.md
node scripts/check-docs.mjs # 硬检查；时效 --base SHA
```

Docker 验收走 `./scripts/start.sh`（差异与排障见 [docs/deploy.md](docs/deploy.md)）；
`start.sh clean` 会销毁容器 + 数据库卷 + `data/`，账号与题库全丢。

## 改造范围速查

原始及后续模块设计共同表达产品意图，不得放宽契约边界：

1. **表名与 Go 包名不改**，只在语义层重映射（`companies` → 赛事/题集，`assets` → 题目资产）。理由：存量查询、索引、前端路由零改动，回滚成本最低。
2. **LLM 提议，确定性探针裁决**。flag 与 checkpoint 判定必须走 `probe/`，不得由 LLM 自证。现有 `prove_goal` 降级为辅助信号。
3. **`tasks.mode` 默认 `'pentest'`，不是 `'solve'`**。写错会把所有存量任务误判为 CTF 题。
4. **多用户改造的唯一风险是横向越权**。新增 `tasks.owner_id` 后必须逐接口补过滤，漏一个即数据泄漏。

## 工程规则（继承自 ARTEX）

- **Go 版本**：`go.mod` 声明 `go 1.26.3`，构建镜像用 `golang:1.26`。
- **前端**：Next.js 16 + React 19，静态导出（`output: "export"`）；`_next/` 目录靠 `go:embed all:` 前缀才能内嵌。
- **数据库迁移**：无需手动执行。每次启动幂等重跑 `schema.sql`，即「重启即迁移」。新增表/列一律用 `IF NOT EXISTS` / `ADD COLUMN IF NOT EXISTS`；改 CHECK 约束照抄 [upstream/artex/db/schema.sql:204](upstream/artex/db/schema.sql) 的 `DO $$` 条件重建模式，不要写成裸 ALTER。
- **启动入口**：必须用 `start.sh` / `start.bat`，不要直接跑 `ctftutor` —— 它负责 SIGTERM 转发（否则 `docker stop` 10 秒后 SIGKILL 硬杀）与崩溃退避重启。
- **凭据**：`.env`、`jwt.key`、`config.json` 不得提交或写入文档正文。

## 与上游的关系

上游 **ARTEX**（AGPL-3.0）已停止维护，快照冻结于 `upstream/artex/`（2026-11-09 快照）。
**已完全脱钩**：无镜像、无发布、无构建期网络依赖，norma 已固化为 `third_party/` 本地副本。
**许可义务**：沿用 AGPL-3.0；若对外提供服务，必须公开完整源码（计划书 §9.3）。

## 文档维护约定

- **单一 owner**：同一事实只写一处。设计细节进计划书，不复制进本文件。
- **本文件体积预算**：≤8KB、单行 ≤400 字。超了就下沉到计划书。
- **`.context/PROJECT_STATE.md`**：开始实现后建立，每轮任务收尾刷新（≤4KB）。
- **决策反馈问卷**：`feedback/`（`YYYY-MM-DD-<主题>.md` 是事实源，同名 `.html` 是填写页）。**会话开工前先扫描该目录**，有 `状态: 待填写` 的问卷就提醒一次；R1–R3 未答的问卷视为复盘门禁未关闭。
- 计划书版本变更时，同步更新本文件的「改造范围速查」——但只放结论，不放论证。

### Agent 协作试行

- 试行：小修只补必要记录，不新增问卷或多本状态账。
- 跨文件功能按「实现者 → 验证者 → 单一收尾者」交接；先读根契约、热状态、当前任务卡，设计按需读，不要求全读历史。
- 任务卡各记一行：读取文档数/字节、改动文档数、纠正过期指令次数、用户行动次数；不建 metrics 系统。
- 验收/补测前先确认目标与停止条件；一条目标一条可判定证据，同一能力不重复造证据。
- 热状态始终≤4KB；不因历史待办重复申请重启/合并，不宣称未经验证的「全绿」；每轮只请用户处理当前最重要的一步。
- 若两个任务仍需反复读四份以上进度文件判断同一状态，先收敛事实 owner，不追加索引、问卷或 Agent。

## 已知约束

- 未配置 LLM 时后端 `engine idle`：能登录、看界面，但任务不会真正执行。
- 单二进制内的 Playwright 浏览器、nmap 等工具链随镜像固定，更新 = 重建镜像；额外工具用 `customtool` 的 `shell` kind 补，或改 Dockerfile 升级镜像。
- 上游快照不含 `node_modules`，前端需先 `npm ci`。

## 实现落点导航

包职责速览与「能力 → 落点」完整对照表见 [docs/architecture.md](docs/architecture.md)，
构建/导出/单二进制命令也在该文件；改动落地后同步刷新它。

**验证命令**：`go test ./probe/ ./score/ ./coach/ ./report/ ./db/ ./server/`。**测试必须指向独立库**
（本机用容器内的 `artex_test`）——测试 Manager 会认领真实任务，跑在开发库上会接管用户正在跑的题；
`CTF_PG_DSN` 不可达或库名不含 `test`/`e2e` 时整体 skip，细节与「假绿陷阱」见 architecture.md。
