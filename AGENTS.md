# CTFTutor 操作契约

基于 **ARTEX** 二次改造的 CTF 解题与教学闭环系统。目标是把 ARTEX 的自主渗透能力重映射为「AI 解题 + 人类选手受指导解题」双模式。

本文件是 agent 每次会话的入口，只放**规则与导航**；细节一律链接。

## 合规边界（硬规则）

**状态：待随实现同步变更。** 当前两套口径并存，实现到对应阶段时必须一起改：

| 口径 | 适用 | 内容 |
|---|---|---|
| 继承自 ARTEX | `upstream/artex/` 及其行为 | 仅限本地隔离环境；禁止对任何线上系统发起扫描、探测或攻击 |
| CTF 模式（计划中） | 本仓库新增的 `mode='solve' / 'coach'` | 按 `task_scope` 白名单放行靶机，见计划书 §9.2 |

竞态说明：在 §9.2 的 `ScopeGuard` 落地之前，**本仓库一律按继承口径执行**，不得连接任何真实外部目标（含比赛靶机）。

## 文档地图

| 知识类型 | 位置 | 说明 |
|---|---|---|
| 契约 | `AGENTS.md`（本文件） | 规则、命令、导航 |
| **改造计划书** | [CTF-Tutor-计划书.md](CTF-Tutor-计划书.md) | **唯一设计依据**：术语对照、结构对齐、双模式、七项新增、分阶段落地 |
| 闭环方法论 | [CTF教学闭环落地路线图.html](CTF教学闭环落地路线图.html) | 上游方法论（五层架构 L0–L4 / P0–P5 / hint ladder / CCI） |
| 上游源码 | [upstream/artex/](upstream/artex/) | ARTEX 快照，只读参考 |
| 上游契约 | [upstream/artex/AGENTS.md](upstream/artex/AGENTS.md) | ARTEX 原始工程规则与事实锚点 |
| 上游架构 | [upstream/artex/README.md](upstream/artex/README.md) | 双图架构、意图生命周期、部署方式 |
| 热状态 | `.context/PROJECT_STATE.md` | 当前阶段与阻塞（建立时再写） |

## 目录结构

```
CTFTutor/
├── AGENTS.md                      # 本文件：契约与导航
├── CTF-Tutor-计划书.md            # 改造计划书 v1.1（设计定稿）
├── CTF教学闭环落地路线图.html      # 上游方法论
├── upstream/artex/                # ARTEX 源码快照（只读，勿在此目录开发）
└── （实现代码将建于本层或独立子目录，见计划书 §10）
```

**关键约定**：`upstream/artex/` 是**只读参考**，不要在其中直接开发。改造代码放在仓库根或新建子目录，通过对比上游理解差异。理由：保留一份干净的上游快照，才能随时 diff 出「我们改了什么」。

## 常用命令

以下命令需在真实实现目录（从 `upstream/artex/` 复制后）执行，**不能直接在 `upstream/artex/` 里跑构建**：

```bash
# 本地开发：后端 :8787 + 流量代理 :8788 + 前端 next dev :5173
./dev.sh

# 测试（Go）
go test ./...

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
- 计划书版本变更时，同步更新本文件的「改造范围速查」——但只放结论，不放论证。

## 已知约束

- 未配置 LLM 时后端 `engine idle`：能登录、看界面，但任务不会真正执行。
- 单二进制内的 Playwright 浏览器、nmap 等工具链随镜像固定；页面「一键更新」只换二进制，不换工具链。CTF 需要的额外工具用 `customtool` 的 `shell` kind 补，或整体升级镜像。
- 上游快照不含 `node_modules`，前端需先 `npm ci`。
- 本仓库当前为纯设计 + 上游快照阶段，尚无实现代码。
