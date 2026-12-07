# CTFTutor

CTFTutor 是基于 ARTEX 改造的 CTF 解题与教学平台，提供题目管理、分级提示、结果验证与复盘。

当前代码覆盖计划书的阶段 A–E，CTF 题库、探针判题、提示闸门、CCI 评分、复习与复盘已经落地。已知限制见[当前状态](#当前状态)。

## 功能

- **解题模式（solve）**：AI 自主执行，flag 和 checkpoint 由确定性探针判定，产出 writeup。
- **指导模式（coach）**：人类选手操作，AI 只按 L1–L4 逐级释放提示；执行类工具走 dry-run，flag 探针结果不向选手回显。
- **确定性判题**：`probe/` 提供 file_exists、output_matches、predicate、port_open、flag_match 五类探针；flag 只比哈希，LLM 不能自证通过。
- **教学闭环**：CCI 部分给分、T/K/R/X 卡点分类、SM-2 复习、39 个内置知识节点与 17 条前置边、一页四格复盘。
- **多用户**：owner / coach / trainee 三角色；任务、附件和统计按归属过滤，越权返回 404。
- **题目管理**：CTFd / ChallengeCard 两段式导入；web / pwn / rev / crypto / misc / forensics 六套赛道 playbook。
- **任务记录**：题目资产、探索图、会话轨迹与操作审批。

## 快速开始

### Docker（推荐用于验收和演示）

```bash
./scripts/start.sh        # 构建并前台启动
./scripts/start.sh -d     # 后台启动
./scripts/start.sh status # 查看容器与访问地址
./scripts/start.sh logs   # 跟随日志
./scripts/start.sh stop   # 停止，保留数据
```

首次启动后访问 `http://127.0.0.1:9787/setup` 创建管理员，之后从 `/login` 登录。默认 PostgreSQL 映射到 `127.0.0.1:5433`，数据保存在 Docker 卷 `ctftutor-pgdata` 与仓库下的 `data/`。`./scripts/start.sh clean` 会连同数据库卷和 `data/` 一起删除，只用于可丢弃的环境。

脚本在容器里完成 Next.js 构建和 Go 编译。首次运行需要拉取 `golang:1.26`、`node:22-bookworm`、`postgres:16-alpine`，耗时取决于网络。

### 本地开发

```bash
cd web && npm ci   # 首次
cd ..
./dev.sh
```

`dev.sh` 启动后端 `:9787`、流量代理 `:9788` 和 Next dev 前端 `http://localhost:5174`。端口与同机的上游 ARTEX（8787/8788/5173）错开；同机再跑一份副本时用 `CTF_DEV_HTTP_PORT` / `CTF_DEV_PROXY_PORT` / `CTF_DEV_WEB_PORT` 换段。有 Air 时后端热重载；缺 Air 时回退 `go run`，Go 改动需经确认手动重启。前端保存触发 HMR，启动与排障见 [部署手册](docs/deploy.md#本机热更新开发)。需要本机 Go 1.26.3、Node 和 Docker；数据库使用 `ctftutor-postgres` 容器（`127.0.0.1:5433`），`config.json` 指向它。

没有配置 LLM 时后端保持 `engine idle`：可以登录和浏览界面，任务不会执行。

## 配置

- 数据库：`config.json` 的 `database` 段，或用环境变量 `CTF_PG_DSN` 覆盖；模板见 `config.example.json`。
- LLM：设置 `ANTHROPIC_API_KEY` 或 `OPENAI_API_KEY`，也可在「系统 → LLM」页面配置。
- `config.json`、`jwt.key`、`.env` 属于本地凭据，不提交。

## 架构

Go 单体后端通过 `go:embed` 内嵌 Next.js 静态导出，数据存 PostgreSQL。资产图跨任务共享，探索图按任务独立，两者通过锚点关联；planner 派发意图，worker 执行并写回，探针负责判定，hint gate 控制提示阶梯，`score/` 和 `coach/` 负责评分与卡点诊断。

完整的组件图和主链路见 [架构图](docs/playbooks/ctftutor-architecture.html)；包职责、能力落点与验证命令见 [docs/architecture.md](docs/architecture.md)。

## 核心目录

```text
cmd/          启动入口
server/       HTTP/API、调度、鉴权、hint gate、题目导入
agent/        planner / worker 循环与 prompt 目录
worker/       统一解题协作：领取、回写与模型中继
executor/     隔离执行器与内置 worker 运行时
platform/     出站 CTF 平台适配、凭据加密与网关
agenthub/     出站线上 agent 平台：会话、派题与模板
connector/    Windows 连接器：配对、发现与运行
probe/        五类确定性探针与 ScopeGuard
traffic/      出站代理与范围裁决
score/        CCI 评分
coach/        卡点诊断与 SM-2
report/       writeup 与复盘
db/           表结构、用户、知识节点
web/          Next.js 前端
skills/       六个赛道 playbook
scripts/      一键启动与部署
docs/         维护层文档
```

完整包职责见 [docs/architecture.md](docs/architecture.md)。

## 测试

```bash
npm --prefix web run check  # 仅 biome
node web/node_modules/typescript/bin/tsc --project web/tsconfig.json --noEmit --incremental false
```

先确认前端依赖已安装；缺本地 TypeScript CLI 时记 blocked，不自动安装。
Go/数据库测试按 [逐包 JSON 验证步骤](docs/architecture.md#验证命令) 执行：私下配置 `CTF_PG_DSN` 指向独立 test/e2e 库，禁止连开发库或启用开发库强制放行；逐包 `-json -count=1`，记录真实退出码与 PASS/FAIL/SKIP。不可达或全 SKIP 不算通过，不用管道截断掩盖失败。

## 参与开发

- 先读 [AGENTS.md](AGENTS.md)（硬规则、命令与合规边界）和 [开发上手](docs/playbooks/onboarding.md)。
- 改文档后运行 `node scripts/check-docs.mjs`，不得新增 error。
- 不提交 `.env`、`jwt.key`、`config.json`；测试必须指向独立 test/e2e 库。

## 合规边界

CTFTutor 的探针与流量出站都经过 `probe.AllowedTarget`，按 `task_scope` 放行：

| 目标类型 | 规则 |
|---|---|
| local | `127.0.0.1` / `localhost` 默认放行 |
| sandbox | 本地 Docker 网段靶机，需在 `task_scope` 登记 CIDR |
| declared | 显式登记的远程靶机，需人工确认后放行 |
| 其他外部目标 | 禁止 |

空白名单只放行回环地址，不会退化成不限制。完整规则和反模式见 [AGENTS.md](AGENTS.md)。

## 文档

| 文档 | 内容 |
|---|---|
| [AGENTS.md](AGENTS.md) | 工程契约、常用命令、合规边界 |
| [CTF-Tutor-计划书.md](CTF-Tutor-计划书.md) | 改造设计与阶段划分（权威设计依据） |
| [.context/PROJECT_STATE.md](.context/PROJECT_STATE.md) | 当前阶段、验证记录、已知边界 |
| [docs/index.md](docs/index.md) | 文档导航：当前文档、计划、手册与验收证据 |
| [docs/architecture.md](docs/architecture.md) | 包职责、能力落点、构建与验证命令 |
| [CTF教学闭环落地路线图.html](CTF教学闭环落地路线图.html) | 上游方法论：L0–L4 / P0–P5 / hint ladder / CCI |
| [CHANGELOG.md](CHANGELOG.md) | 本项目变更日志（最近 3 个版本，历史归档 changelog/） |

## 当前状态

活跃工作与下一步见 [.context/PROJECT_STATE.md](.context/PROJECT_STATE.md)，当前实现与验证入口见 [docs/architecture.md](docs/architecture.md)。历史验证与遗留边界见 [脱敏历史快照](changelog/2026-11-16-project-state-snapshot.md)，不据历史记录宣称当前全绿。

## 上游与许可

上游 ARTEX 源码快照已移除；上游已停止维护，本项目独立演进，源码追溯以 git 历史为准。

本项目沿用 ARTEX 的 **GNU Affero General Public License v3.0（AGPL-3.0）**，完整条款见 [LICENSE](LICENSE)。若修改后的版本向网络用户提供服务，需要公开对应源码。

---

使用前请确认目标属于你或已获得明确授权，并遵守所在地区的法律法规。
