# 架构与实现落点

> 状态型文档：写「现在是什么」。能力 → 文件的对照表由 [../AGENTS.md](../AGENTS.md) 下沉至此，
> 每次实现收尾同步刷新。设计依据仍是 [CTF-Tutor-计划书](../CTF-Tutor-计划书.md) 与 [plans/](plans/) 各设计稿。
>
> 最后更新：2026-11-16

## 包职责速览

| 包 | 职责 | 关键约束 |
|---|---|---|
| `db/` | 持久化、账本、幂等与状态迁移 | 启动幂等重跑 `schema.sql`；改 CHECK 走 `DO $$` 条件重建 |
| `server/` | HTTP 路由、业务编排、权限与脱敏 | 写路由 owner-only；越权一律 404 |
| `agent/` | worker / planner 循环、prompt 目录 | `mode='coach'` 时执行类工具转 dry-run |
| `probe/` | 确定性裁决（五类探针 + `AllowedTarget`） | 唯一裁决入口，LLM 不得自证 |
| `score/` | CCI 评分 | 纯函数，同输入必同输出 |
| `coach/` | 卡点诊断 + SM-2 | 规则先行；LLM 只复核措辞且必须引用 `activity.id` |
| `report/` | writeup / 复盘 | 复盘严格一页四格 |
| `platform/` | 出站 CTF 平台（D2）+ 凭据加密 + 网关 + 对齐 | 凭据字段 `json:"-"`；出站全过 `gateway` |
| `agenthub/` | 出站线上 agent 平台（会话/派题/模板适配） | flag 只由本地 `flag_match` 裁决 |
| `web/` | Next.js 16 前端，静态导出 | `_next/` 靠 `go:embed all:` 前缀内嵌 |
| `skills/` | 六个赛道 playbook | 绑定 worker/planner/coach |

## 能力 → 落点对照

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
| 线上 agent 平台枢纽 | `agenthub/`、`server/agenthub_*.go`、`db/agenthub.go` | 4 张表（连接/会话/回合/流水）+ 三种 API adapter（openai-chat / anthropic / http-template）+ LLM 一句话 suggest；全局抽屉与 `/ctf/agent-hub` 管理页 |
| CLI 智能体（claude/custom） | `agenthub/cli/`、`server/agenthub_spawn.go`、`server/agenthub_dispatch.go` | 五值 adapter_kind；argv 直构 spawn（Windows taskkill `/T` 杀进程树）；stream-json 解析进 `agent_session_turns`；workdir 默认 `data/agent-work/sess-*`（不得等于 taskProbeDir） |
| 入站 MCP server | `server/mcp_agent.go` | `POST /mcp` 手写 JSON-RPC 子集；会话级令牌（内存、24h、绑 session→task、连接禁用/会话终态即失效）；七工具：brief/scope/probe/submit_flag/report_progress/extend_env/get_attachment |
| LLM 一句话找题 | `server/platform_suggest_challenge.go` | 真实题库清单（≤500）喂 LLM → `FilterSuggestCandidates` 白名单防幻觉 → 空结果合法；`POST /api/platform/challenges/suggest` |
| 平台适配层框架 | `platform/tpl`、`platform/spec`、`platform/ctf2adapt`、`db/platform_adapter.go`、`server/platform_adapter_{api,client,suggest}.go`、`web/.../ctf/platform/adapter-workbench.tsx` | 数据驱动 spec + 五预设 + 证据闸门 + 生成式接入；开关 `platform.adapters_enabled`（关闭时整组路由 404） |

## 构建与检查命令

日常三条（`./dev.sh`、`go test ./...`、`cd web && npm run check`）在
[../AGENTS.md](../AGENTS.md) 的「常用命令」；这里是发布与专项对账用的完整集：

```bash
# 知识包质量对账（pack JSON vs gold；阈值见计划书 §14.2）
node scripts/kb_metrics.mjs --pack <pack.json> --gold <gold.json>

# 前端静态导出（内嵌进二进制用）
cd web && NEXT_EXPORT=1 npm run build:static

# 单二进制编译（必须先导出前端并拷入 server/webui/dist）
CGO_ENABLED=0 go build -tags embedui -o artex ./cmd/artex

# Docker 部署
docker compose up -d
```

Docker 验收/演示另有 `./scripts/start.sh` 一套栈，见 [deploy.md](deploy.md)。

## 验证命令

```bash
go test ./probe/ ./score/ ./coach/ ./report/ ./db/ ./server/
```

数据库相关测试需要 `ARTEX_PG_DSN`；不可达时自动 skip。**测试必须指向独立库**（本机用容器内的
`artex_test`）：测试 Manager 会认领真实任务，跑在开发库上会接管用户正在跑的题。
测试入口统一走 `db.TestDSN()`，库名不含 `test`/`e2e` 时整体跳过（`ARTEX_ALLOW_DEV_DB_TESTS=1`
可强制放行）。测试库被多次跑污染后个别用例会失败，用全新库重跑即可确认。

**假绿陷阱**：`ARTEX_PG_DSN` 密码写错时 `openTestDB` 判 PG 不可达即 skip，整套 db/server
用例会「静默全绿」。改动后先确认输出里有实际 PASS 计数，而不是 `no tests to run`。

## 变更历史

- 2026-11-16 从 `AGENTS.md` 的「实现进度与关键落点」下沉建立；补包职责速览、AgentPlatformHub 与
  平台适配层框架两行、假绿陷阱说明；同日再承接 `AGENTS.md` 压缩搬出的构建与检查命令集。
