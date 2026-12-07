---
title: Benchmark Harness 与技能自动沉淀设计
type: design
date: 2026-12-01
---

# Benchmark Harness 与技能自动沉淀

> 2026-12-01 用户确认方向与档位（评测基准 + 独立评审 agent + M3 全自动应用，合并一份计划）。本文件是设计稿，实施计划另行成文；不代表功能已交付，不自动 commit、push 或重启。

## 1. 目标与已拍板决策

两条相互衔接的闭环：

1. **Benchmark harness**：固定题集、独立环境、可重复跑批，输出解题率/耗时/token/失败原因，并支持两批次对比。
2. **技能自动沉淀（M3）**：批次对比结果交给独立评审 agent，产出结构化 finding 与技能补丁；确定性门禁通过后自动写入 `skills/`，自动创建验证批次，按 holdout 回归判据决定保留或回滚。

已拍板（不要重新发散）：

- 语料 MVP 为 10–20 道离线/回环题，准入与 `buildEvaluationSnapshot` 同规则。
- 跑批在**独立验收栈**（独立库 + 独立端口 + 独立 LLM profile）上进行，不复用开发库与 `artex_test`。
- 对比形态为**两组批次对比**；CLI 产出 JSON/Markdown 归档，页面提供并排查看。
- 评审自动化档位为 **M3**：门禁通过即自动应用、自动验证、失败自动回滚。
- 技能写入**仅限追加式补丁**；不新建技能、不改 frontmatter、不删除内容。
- git 提交永远留给人；脚本只改工作区文件。

## 2. 已核实现状

| 能力 | 现有落点 | 对本设计的意义 |
|---|---|---|
| 评测批次/题项/尝试三表、租约调度、取消/继续、逐题 snapshot | [db/schema.sql](../../db/schema.sql)（`evaluation_batches/items/attempts`）、[server/evaluation.go](../../server/evaluation.go) | 直接复用，不新建调度器 |
| 批次已带 `strategy`、`role_snapshot`、`budget` 列 | schema `evaluation_batches_strategy_check` | 对比维度可落库 |
| 汇总只有 `total_items/passed_items/item_counts/attempts` | [server/evaluation.go:304](../../server/evaluation.go#L304) | 需新增指标读取层 |
| 模板准入：solve + 自动验证 + 非平台在线题 + 回环 + ≥1 个 flag 探针 checkpoint | [server/evaluation.go:58](../../server/evaluation.go#L58) | 语料筛选与预检的唯一判据 |
| `run_model_calls` 仅 planner/worker 中继路径写入，role 约束为 `('planner','worker')` | [db/schema.sql](../../db/schema.sql)、`budget_provider.go`、`worker_model_relay.go` | token 指标只覆盖 `planner_worker`；reviewer 成本走 `llm_usage/llm_record` 既有审计，不扩 role（实施修订 2026-12-01） |
| `skills/` 为 10 个 SKILL.md playbook；`ToolAugment` 每次装配工具时 `skill.LoadDir` | [server/assembly.go:41](../../server/assembly.go#L41) | 技能热加载，改文件下个 attempt 生效 |
| 容器栈 `start.sh` 以 `:ro` 挂载 skills；compose 可写；`/api/skills` 有创建/上传写路径 | `scripts/start.sh`、`docker-compose.yml`、`server/server_mgmt.go` | 写盘由宿主机侧编排负责，服务端只分析 |
| LLM 复核先例：严格 JSON → citation 必须落在轨迹 → 拒 flag 形态 → 长度上限，不落库 | [server/diagnosis_review.go](../../server/diagnosis_review.go) | 门禁与输出契约直接沿用该模式 |
| `coach.Classify` 确定性瓶颈诊断（T/K/R/X） | [coach/coach.go](../../coach/coach.go) | reviewer 的结构化输入，减少自由发挥 |
| `settings` key/value + `getSettings/putSettings` | [db/settings.go](../../db/settings.go)、[server/server.go:3752](../../server/server.go#L3752) | `reviewer_profile_id` 落这里 |
| 工具事件脱敏 `redactToolEvents`/`redactToolText` | `server/agenthub_dispatch.go` | 轨迹进 reviewer 前复用 |
| 评测页 `/ctf/evaluations`、`getEvaluation` 详情 | `web/src/app/(main)/ctf/evaluations/page.tsx` | 指标与对比 UI 的挂靠点 |

没有现成的 retro/评审代码；`hint_generate`、`report_api` 与本题无关。

## 3. 总体架构

```
corpus.json（固定题集 + holdout 标记）
   │
   ▼
eval-bench.mjs ── 建批次（独立验收栈）──► server: evaluation_* 三表
   │                                        │
   │  ◄── 指标/对比 API ◄──────────────────┘
   ▼
POST /api/ctf/evaluations/{id}/retro ──► reviewer（独立 profile，只读）
   │                                  └─ findings + 补丁 + 证据 id
   ▼
宿主侧：门禁复核 → 备份 → 写入 skills/<name>/SKILL.md（仅追加）
   │
   ▼
自动创建验证批次（失败子集 + holdout）→ compare 判定
   │
   ├─ 通过 → 标 verified，打印 git diff（不提交）
   └─ 不通过/验证批次故障 → 恢复备份，标 reverted（fail-closed）
```

职责边界：

- **服务端**：评审输入组装、reviewer 调用（预算记账）、服务端门禁、提案审计表、指标与对比只读接口。不写 `skills/`。
- **宿主侧脚本**：语料构建、跑批、应用补丁、备份/回滚、验证批次编排、报告归档。拥有文件系统与 git 邻近操作。

## 4. Stage A：Benchmark Harness

### A1 语料层 `scripts/eval-corpus.mjs`

- 来源：本地 CTFd mock（8090）离线附件题 + 既有合格任务。
- 每条候选按 `buildEvaluationSnapshot` 同规则预检（solve / 自动验证 / 非平台在线题 / 回环或无 host / 仅 flag 探针 / ≥1 checkpoint），不合格给出原因。
- 产物 `data/eval/corpus.json`：`{created_at, tasks:[{task_id, name, category, holdout}], snapshot_sha256[]}`。
- **holdout 在语料创建时固定为 25%**（10 题取 2–3 题，20 题取 5 题），此后不参与评审证据。
- 导入动作（建 task + flag checkpoint + 附件）与筛选分离：导入一次性执行，语料文件只记录结果。

- 服务端新增 `POST /api/ctf/evaluations/preflight`：接收 `task_ids`，逐题返回是否合格与原因，规则与 `buildEvaluationSnapshot` 同源，供语料脚本唯一判据。

### A2 跑批层 `scripts/eval-bench.mjs`

- 登录目标栈（独立验收库，建议新库 `ctftutor_eval`，不复用 `artex_test`）。
- 建批次参数：`task_ids`=corpus、`strategy`、`connection_id`、`budget`、`max_concurrency≤3`、`max_attempts=1`、`attempt_timeout`、`batch_seconds`。
- 轮询至终态，导出 `report.json` + `report.md`（含批次元数据、逐题结果、失败原因、指标）。
- 幂等：`request_id` 复用；同语料同策略重复执行不产生重复批次。

### A3 指标层（server 增量）

- 扩展 `evaluationSummary` 或新增 `GET /api/evaluations/{id}/metrics`（owner 404）：
  - 批次：通过率、尝试数、总墙钟、p50/p90 每题目耗时；
  - 逐题：终态、墙钟、失败原因计数；
  - token：经 `evaluation_attempts.session_id` → `run_model_calls` 聚合 `usage`；
    `direct_cli` 无账本，字段显式返回 `null` 并标注原因，不伪造 0。
- 不做金额成本（缺 profile 定价表，二期议题）。

### A4 对比层

- `GET /api/ctf/evaluations/compare?base=&cand=`：两侧均须 owner 可见；按 `snapshot.source_task_id` 对齐（同一语料保证 task_id 一致），缺失对端时单列。
- 输出逐题 delta（通过、token、墙钟、失败原因变化）+ 汇总 delta；不可比的指标（一侧 direct_cli 无 token）标 `n/a`。
- 页面：评测详情加指标表；新增最小对比视图（选两个批次 → 并排表格）。CLI 报告为归档证据。

## 5. Stage B：技能自动沉淀（M3）

### B1 触发与编排

- 入口：`eval-bench.mjs run --auto-retro`。批次完成后由 CLI 调用 `POST /api/ctf/evaluations/{id}/retro`，服务端执行评审后返回 findings；CLI 继续应用与验证。
- 每批次仅评审一次（`request_id` 幂等）；全局开关 `auto_skill_apply` 默认关；每批 ≤3 条提案。

### B2 Reviewer 输入与独立性

- 输入：对比 diff、逐 attempt snapshot/终态/`terminal_reason`、`coach.Classify` 诊断、脱敏后的会话轨迹（`redactToolEvents` 口径）、相关 SKILL.md 全文、当前语料 holdout 标记。
- 题面、附件、轨迹一律视为**不可信数据**：prompt 中隔离并声明；reviewer 无工具、只输出结构化 JSON。
- `reviewer_profile_id`（settings）必须存在且与批次解题 profile 不同；缺失或相同 → fail-closed，返回明确拒绝原因。优先跨厂商。
- 成本：reviewer 调用经 `providerForProfile` 包装，用量落既有 `llm_usage`/`llm_record` 审计；单次调用 `MaxTokens` 上限，不新增账本表。

### B3 输出契约与门禁

finding 结构：

```json
{"pattern":"…","category":"web","evidence_attempt_ids":[12,17],
 "counter_evidence":"…",
 "edit":{"skill":"ctf-web","section":"常见坑","patch":"…"},
 "rerun_task_ids":[3,9]}
```

服务端门禁（fail 即拒，返回原因）：

1. JSON schema 合法；`edit.skill` 必须已存在。
2. `evidence_attempt_ids` 全部属于该批次且为失败尝试；**同一模式 ≥2 条证据**。
3. 补丁仅允许追加：不改 frontmatter；diff ≤20 行；目标文件改后 ≤ 现有体积预算。
4. 补丁内容扫描：flag 形态、token/密钥、内网地址、越权指令（扩大目标范围）、"忽略以上指令"类注入文本 → 拒绝。
5. 去重/冲突：与既有章节相似度超阈值 → 拒绝并建议合并（本期不自动合并）。
6. `rerun_task_ids` 必须是语料内非 holdout 的失败题。

宿主侧应用前复核同一组门禁，并额外校验文件 sha 未被并发修改。

### B4 应用、验证与回滚

- 应用：备份 `data/skill-backups/<utc-ts>/<skill>/SKILL.md` + sha256 → 追加补丁 → 记录 `skill_proposals` 状态 `applied`。
- 自动创建验证批次：失败子集 + **全部 holdout 题**，同策略、同连接执行。
- 判定（全部满足才保留）：
  1. holdout 通过率不低于基线（允许 0 题回归）；
  2. 失败子集中至少 1 题转绿；
  3. 验证批次无 `error/blocked` 类基础设施故障。
- 通过 → `verified`；不通过或验证批次故障 → 恢复备份并核对 sha，`reverted`（fail-closed）。
- 所有状态与证据落 `skill_proposals`；`git diff` 打印给用户，不做 commit。

### B5 数据与协议

新表 `skill_proposals`：`id, owner_id, base_batch_id, cand_batch_id, finding JSONB, patch TEXT, status(proposed/applied/verified/reverted/rejected), reject_reason, verification_batch_id, applied_at, verified_at, created_at`。

新增设置键：`settings.reviewer_profile_id`、`settings.auto_skill_apply`。不改 `run_model_calls`。

## 6. 安全与合规边界

- ScopeGuard 与探针裁决不变；技能补丁不得引入越界目标指令。
- reviewer 不接触凭据明文；轨迹脱敏复用现有规则。
- 全部新接口 owner 限定，跨 owner 一律 404。
- 服务端不写 `skills/`，容器 `:ro` 挂载保持；写盘只发生在宿主机工作区。
- 不自动 commit/push；备份与 sha 记录保证可回滚。

## 7. 验收判据

1. 语料脚本产出 ≥10 道合格题，全部通过 snapshot 预检；不合格题带原因。
2. 独立验收栈真实跑完一个批次（`completed`），报告 JSON/Markdown 落盘；指标抽样 3 题与手写 SQL 对账一致。
3. 两组批次 compare 产出可解释 delta；direct_cli 的 token 字段为 `null` 且有标注。
4. 真实批次触发 retro，产出 ≥1 条带证据 id 的 finding；门禁拒绝样本（flag/越权/证据不足/超行数）各至少 1 例负向用例。
5. 补丁自动落盘 + 备份存在 + sha 可核；`git diff` 可见且无自动提交。
6. 构造回归补丁时验证批次触发自动回滚，文件 sha 恢复原值。
7. reviewer 与 solver 同 profile 时评审被拒。
8. 跨 owner 访问 retro/proposals/metrics/compare 全 404；既有测试与文档门禁全绿。

## 8. 非目标

- 自动 git commit/push、新建技能目录、修改 frontmatter。
- 金额成本核算与定价表。
- 平台在线题、Pwn/Rev 可执行语料（沿用既有隔离硬边界）。
- suite 表、基线指针、长期回归门禁体系（二期）。
- UI 端的全自动触发（M3 的自动化入口是 CLI；页面只展示与审阅）。

## 9. 风险与取舍

- **M3 残余风险**：holdout 仅 2–5 题，拦不住小幅污染；由「追加式 + 20 行 + 证据 ≥2 + 自动回滚」共同压缩影响面，用户已接受。
- **过拟合**：技能可能向 benchmark 语料收敛；holdout 与模式化表述约束为最低防线，二期再引入多语料。
- **成本**：评审 + 验证批次双重消耗；由每批一次、≤3 条、budget 上限约束。
- **口径差异**：`direct_cli` 无 token 账本，跨策略对比时只比解题率与耗时。
- **skill 热加载**依赖每次工具装配重新 `LoadDir`；若未来改为缓存注册表，验证重跑前需显式重载。

## 10. 未决问题（实施前定）

- 验证判据的数值细节：holdout「不回归」是否允许 1 题波动？建议零回归（fail-closed）。
- reviewer 默认 profile：建议要求显式配置，不设隐式默认。
- 验证批次的尝试上限：建议 1 次，避免为「验证」放大成本。
