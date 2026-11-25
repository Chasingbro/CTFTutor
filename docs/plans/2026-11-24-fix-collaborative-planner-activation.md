---
title: 协作派题平台 planner 激活接线修复 - Plan
type: fix
date: 2026-11-24
artifact_contract: ce-unified-plan/v1
product_contract_source: browser-acceptance-ae6-gap
execution: code
---

# 协作派题平台 planner 激活接线修复 - Plan

## Goal Capsule

- **Objective**：协作派题（planner_worker）后平台 planner-only 引擎真正激活，自主产出意图供隔离 guest 领取，闭合 planner→意图→worker→模型时间线（AE6 判据 B）。
- **Means**：在统一派题入口与重启恢复路径接线 `engine.Run`（检测协作 ref → planner-only、零宿主 worker），不改 planner-only 引擎本体语义。
- **Authority**：根 AGENTS.md 优先；[统一解题计划](2026-11-23-1010-feat-isolated-planner-worker-plan.md) 拥有 KTD2/KTD3 协作合同；本文只修激活接线，不放宽隔离/凭据/裁决边界。
- **Execution profile**：一份修复交付；本文不是实施/起栈/付费/重启/提交/合并/发布授权。
- **Stop conditions**：出现宿主 worker 旁路、跨题访问、答案/key 泄漏、旧租约调用、假清理或并发槽语义破坏，停止并报告。

---

## Baseline And Root Cause（2026-11-24 只读核实，基线 master `3da7050`）

**症状**：浏览器/API 派题后 `collaborative_runs.planning_epoch=0`、`planning_owner` 空、`run_model_calls=0`、task 仍 `created`；guest 只能领手工种子意图，自主规划循环不跑。

**根因——planner-only 引擎已实现但无激活路径**（三条路径全断）：

1. **派题不触发引擎**：`solveRunDispatch` 准入+环境+启动授权后直接返回，无 `engine.Run`/`launchTask`/`Notify`（[server/collaborative_run_api.go:240-318](../../server/collaborative_run_api.go)）。
2. **startTask 被 409**：`HasActiveCLIRun` 把协作会话（kind=cli、status open）计入 → 「已有进行中 CLI 运行，不能同时启动内置引擎」（[server/challenge_dispatch.go:138](../../server/challenge_dispatch.go)；[db/agent_lease.go:163](../../db/agent_lease.go)）。
3. **重启恢复显式跳过**：`restoreTaskRuntimes` 对 `isolatedCollaborativeTask` 直接 `continue`「跳过执行恢复…不拉起宿主 planner」（[server/server.go:383-389](../../server/server.go)）。

`startCollaborativePlanner`（[server/engine.go:801](../../server/engine.go) → [server/collaborative_engine.go:101](../../server/collaborative_engine.go)）仅经 `engine.Run` 可达；`engine.Run` 对协作 ref 走 planner-only（workers=0、goroutines=2、collabPrepare=dropTaskAgents 已接线 [server/server.go:267](../../server/server.go)）。

**为何既往全绿未暴露**：平台层 E2E 只验准入/投影/取消/清理；builtin 真容器 E2E 用手工 `Exploration.AddIntent(...,"planner")` 种子意图（[server/collaborative_builtin_e2e_test.go:77](../../server/collaborative_builtin_e2e_test.go)），均绕过自主 planner 激活。

**已核实可用要素**：
- `Manager.Task(id string) (*Task, bool)`（[server/manager.go:1724](../../server/manager.go)）按 ID 取内存 *Task。
- `engine.Run` 用 `started.LoadOrStore` 幂等（已启动仅 Notify，[server/engine.go:785](../../server/engine.go)）。
- `plannerLoop` 仅需非 paused/非 terminal（[server/engine.go](../../server/engine.go) plannerLoop 头部），`created` 任务可跑。
- `activePlannerWorkerRun` 读活跃协作运行（会话 open/awaiting_reply 且租约未过期，[server/collaborative_engine.go:46](../../server/collaborative_engine.go)）。

---

## Fix Design

### U1 派题入口激活（核心）

在 `solveRunDispatch` 新运行成功路径（`CreateExecutorRunStart` + audit 之后、`writeJSON` 之前；`res.Existing` 幂等分支不重复激活）触发：

```go
if t, ok := s.m.Task(strconv.FormatInt(taskID, 10)); ok {
    s.engine.Run(s.ctx, t)
}
```

- `engine.Run` 检测 `collaborativeRun(t)!=nil` → planner-only、零宿主 worker、collabPrepare 丢弃宿主 bundle。
- 幂等：`started.LoadOrStore` 保证不双启；`res.Existing` 分支提前返回，不激活。
- 取不到 *Task（理论上不应发生，题已存在）：记日志降级，不阻断派题响应（环境/启动授权已成立，执行器侧仍可领手工意图）——**此降级是否可接受留 GPT 审查**。

### U2 重启恢复激活

`restoreTaskRuntimes` 对协作任务不再整体 `continue`：保留「不重置 running 意图」（guest 持有意图），但调用 `engine.Run` 拉起 planner-only（非宿主 worker）。即把跳过段改为「跳过宿主恢复 + 起协作 planner」。

- 仅对仍有活跃协作运行（`activePlannerWorkerRun!=nil`）的任务激活；终态/无活跃运行不拉起。
- 与 U1 共用 `engine.Run` 幂等，重启后不双启。

### U3 并发槽与任务状态语义（需 GPT 审查拍板）

- **并发槽**：`engine.Run` 直接调用绕过宿主 FIFO（`admitTask`），但 `occupiesConcurrencySlot` 按 `ActiveLLMCalls` 计数，协作 planner 的 LLM 调用可能占宿主并发槽。决策候选：(a) 协作运行不计宿主并发槽（执行器持有，平台 planner 轻量）；(b) 计入但独立上限。**默认倾向 (a)**，需审查确认不破坏 FIFO 公平性。
- **任务状态**：协作运行生命周期由 `agent_sessions`/`collaborative_runs` 跟踪，task 状态可保持 `created` 直至 planner goalless finalize 置 done。决策：派题激活时是否同步置 task `running`（UI 文案一致）。**默认保持现状**（plannerLoop 自管终态），需审查确认 UI 不误导。

### U4 回归证据（不手工种子意图）

新增/扩展 opt-in E2E：派题后**不手工 AddIntent**，用 fake planner provider 产出意图，断言：
- `planning_epoch>0`、`planning_owner` 非空（租约取得）。
- planner 自主创建意图（`exploration` 节点来源 planner）。
- `run_model_calls>0`（planner 模型调用落账）。
- guest 经 MCP 领取自主意图（assignment 落库）。
- 取消/清理终态一致；宿主 worker=0（独立取证）。
- 重启恢复：杀引擎再起，协作 planner 续租约/续规划（U2）。

---

## Acceptance Evidence

- 离线：`go test ./server/ ./db/ ./executor/`（独立库）全绿；新 E2E 自主 planner 激活 PASS（无手工 AddIntent）；verify-collaborative-worker.mjs 门禁不退化。
- 真实浏览器（GPT 验证官，CDP 法）：AE6 判据 B 运行态时间线（role/slot/intent/model/seq）PASS；A DTO 修复渲染（历史按钮「会话 N（planner_worker）」、刷新恢复）PASS；C 取消中间态、D 清理对账、E 终态重派、F 幂等+宿主 worker 零、G assignment 终态收敛逐条取证。
- 证据含源码 SHA、端口/库名、planning_epoch/run_model_calls/assignments 查询、清理盘点、截图；敏感值脱敏。

## Risks And Rollback

- **风险**：并发槽语义改动可能影响宿主任务 FIFO；重启恢复改动可能误拉起终态运行。U3 默认保守（不计槽/保持状态），U2 仅活跃运行激活。
- **回滚**：修复集中在 `solveRunDispatch` 尾部 + `restoreTaskRuntimes` 跳过段；单提交可 revert，不动 planner-only 引擎本体与隔离边界。
- **禁触**：planner-only 引擎本体语义、KTD6 帧管道、凭据/裁决/隔离硬边界、direct_cli 与 3425 ACL。

## Open Decisions（交 GPT 审查）

1. U1 取不到 *Task 的降级是否可接受（还是必须保证激活否则派题失败）。
2. U3 并发槽：协作运行是否计宿主并发槽（默认不计）。
3. U3 任务状态：派题激活是否置 running（默认保持）。
4. U2 重启恢复：是否需续规划租约代次（epoch）还是沿用当前活跃 ref。
5. U4 fake planner provider 是否足以证明激活，还是必须真实模型批次（付费另授）。

---

## GPT 审查修订（2026-11-24，verdict=APPROVE_WITH_CHANGES）

只读源码审查核实根因三断点成立，但揭示「仅接线 engine.Run」不足以闭合自主循环。修订设计如下（覆盖上文 U1–U4 默认）：

**根因表述更正**：不是「引擎无激活路径」，而是「协作派题与恢复缺少可靠显式激活」。存在第四条路径 `POST /api/active` setActive → `engine.Run`（[server/server.go:1307](../../server/server.go)）；周期 scheduler 5s 并发 reconciliation（[server/scheduler.go:36](../../server/scheduler.go)）。

**P0 必改**：
1. **goal bootstrap**：fresh defer_start 题无 open goal（[db/tasks.go:212](../../db/tasks.go) 只建 exploration+origin fact），plannerLoop `HasOpenGoal()==false` 直接 return（[server/engine.go:886](../../server/engine.go)）。协作派题须 `t.Store.AddGoal(payload,"planner")` 建 open goal（不复用可能起宿主执行的 launchTask/createGoals 整链）。
2. **fail-closed 激活**：`collaborativeRun` 查询失败返回 nil → `engine.Run` ref=nil 回退宿主 worker（[server/engine.go:776](../../server/engine.go)）。新增 `Engine.RunCollaborative(ctx,t,ref)` 用**已确认 ref**直起 planner-only，ref=nil 即报错，绝不回退宿主；消除检查—使用窗口。
3. **started 按 task 去重**：`LoadOrStore` 非 session/epoch；已有宿主 runtime 时只 Notify 不切换。协作任务激活路径（dispatch/active/restore）统一走 RunCollaborative，确保 planner-only；startTask 已被 HasActiveCLIRun 409，不会先起宿主。

**P1**：
4. **complete_intent 补 NotifyDone**：现 handler 只 CompleteIntent 无 NotifyDone（[server/mcp_worker.go:221](../../server/mcp_worker.go)），planner 心跳最低 600s（[server/engine.go:824](../../server/engine.go)）→ guest 完成后不及时续规划。CompleteIntent 成功后取 *Task 调 `NotifyDone(intentID)`。
5. **并发槽**：GPT 反对「不计槽」——planner 是真实宿主模型负载，保留全局准入/FIFO（不改 occupiesConcurrencySlot）；独立 planner 上限另决策。
6. **幂等重试**：res.Existing 分支不永久跳过恢复检查；首次激活中断窗口可重试自愈。
7. **U2 重启**：仅活跃 ref 激活；terminal 不启、persisted paused 保留 Pause 屏障、guest running 意图/generation 不重置；epoch 沿用 session lease_epoch，新 planning owner 经租约 CAS 接管（旧 owner 写被 fencing 拒）。

**拍板**：① Task 缺失不能静默成功（前置验证或明确失败/待恢复并收敛资源）；② 保留并发准入/FIFO；③ 不写 running（DTO 已投影 running，写持久态破坏幂等准入 [db/agent_lease.go:49](../../db/agent_lease.go)）；④ 重启沿用 session epoch；⑤ fake 足够（保留真实 runtime/预算链，不 mock planner.Plan）。

**U4 回归断言（不手工 AddIntent）**：defer_start 建题零人工 goal/intent → 派题后 goal 就绪 + planning_owner 非空 + epoch 相符 → **role=planner** 模型调用落账 → planner 自主建意图 → guest MCP 领取同一意图 → **guest 完成后下一轮自主规划**（验证 NotifyDone 时效，非仅首轮）→ 宿主 worker 模型/领取/执行零 → 重启新 owner 接管 + guest generation 不变 + paused/terminal 不误启 → 取消停规划 + 清理 + 终态重派。验证 `go test -count=1 -v`，全 SKIP/缓存不算过。

**goalless 终态更正**：created 且 FirstRunAt=0 禁止 goalless finalize（[server/engine.go:1304](../../server/engine.go)）；无 timeout 不盖 first_run（[server/engine_timeout.go:96](../../server/engine_timeout.go)）。

---

## 第一轮实施与验证（2026-11-24，提交 `77c3e24`）

**已落地**：`Engine.RunCollaborative`（fail-closed，confirmed ref，无宿主回退）；`activateCollaborativePlanner`（goal bootstrap + 确认 ref + RunCollaborative）接派题新运行/幂等恢复/重启恢复；`complete_intent` 补 `NotifyDone`。

**验证绿**：
- 新回归 `server/collaborative_activation_test.go` 3 PASS（自主激活：无 open goal→bootstrap→取得规划租约→planner 跑模型轮；幂等不重复 goal；fail-closed nil ref 报错不起 runtime）。
- 全量回归 db 105s / server 476.8s / executor 19.8s ok（db 须单独库跑，db+server 同库并行会因 notification_events 交叉污染假失败）。verify 15 PASS。
- **端到端 API 实证（修复版后端 + 真实 Magpie profile + builtin executor）**：派题即 `planning_epoch=1 / planning_owner=set / goals=1`（修复前全 0）——**激活接线缺口已闭合**。

## 第二轮待修：协作 planner provider 选择（端到端实证新发现）

**症状**：激活后 planner 取得租约+bootstrap goal，但 60s 内 `run_model_calls(role=planner)=0`、无自主意图；后端日志「no LLM provider configured — engine idle」，无「规划中」。

**根因（第二层，独立于激活接线）**：
1. `taskLLMRuntime.current()`（[server/task_llm.go:123](../../server/task_llm.go)）只从 agent 绑定 / 任务 LLM 链 `pt.LLMProfileIDs` / globalProvider 选 provider，**不认 `collaborative_runs.planner_profile_id`**。协作任务无 task 级 LLM 绑定 → current() 报「no available fallback LLM provider」。
2. resolver（[server/server.go:254](../../server/server.go)）先查 `taskRuntimeAvailable(t,"planner","worker")`（[server/task_llm.go](../../server/task_llm.go)），同样不认协作 planner profile；且要求 planner+worker 双就绪，协作是 planner-only（worker 在 guest）。
3. `agentsForTask` 无协作分支，按 task LLM 态造宿主 planner+worker。

**修复方向（待第二轮设计+审查）**：为 planner/goals 角色增协作 provider 解析（`collabProviderForProfile(run.PlannerProfileID)`），接入 current()/activeCfg()/taskRuntimeAvailable()；resolver/agentsForTask 协作感知（planner-only，不要求宿主 worker）。预算链 `plannerBudgetFor`/`WrapPlannerBudget` 已就绪可复用。需独立审查并发/重启/终态语义后实施，再端到端复验 role=planner 落账 + 自主意图 + guest 领取 + 完成后续规划。

## 第二轮实施与审查（2026-11-24，GPT APPROVE）

**落地**：`collabRoleProvider` 四返回三态（无协作运行→普通链 / 协作可用→用协作 profile / 协作解析失败→err fail-closed）；current()/activeCfg()/taskRuntimeAvailable() 协作检查**置于 agent binding 之前**且遇 err 阻断回退；resolver 协作 planner-only；`collabProviderOverride` 测试注入缝。

**GPT 首轮 REJECT 2 P1 → 修复 → 复审 APPROVE（P1 全 CLOSED）**：
- P1-1 构造失败静默回退宿主 → 三态 fail-closed（current 返 err / activeCfg+readiness 返 false），禁 task/global 回退。
- P1-2 binding 抢占协作 profile（pool fallback/隐藏重试/账本身份不符）→ 协作优先于 binding，绕过 pool；Retry 负值。

**验证绿**：新测试 TestCollaborativePlannerProviderSelection（无 global 解析协作 profile + role=planner 落账）/ FailClosedOnConstructionFailure / WinsOverGlobal / WinsOverBinding 全 PASS；预算测试经 useCollabFakeProvider 注入协作路径仍 PASS；全量 server 372s / db 121s / executor 20s ok；verify 15 PASS。GPT 复审 18 测试 PASS/0 FAIL/0 SKIP。

**仍待**：真实模型/guest 端到端（role=planner 落账 + 自主意图 + guest 领取 + 完成后续规划）+ 浏览器 AE6 全绿，需起栈授权批次。

## 真实端到端 + 浏览器 AE6（2026-11-24 起栈批次）

**真实模型/guest 端到端实证（修复版后端 + Magpie deepseek-v4.1-flash + builtin executor）**：派题即 planning_epoch=1/owner=set；planner 真实模型 2 settled 调用 + **自主创建 2 意图**（无手工 AddIntent）；guest 经 MCP 领取 2 意图（assignments=2）+ 17 settled worker 调用（2 断流宽限回收）。**激活+provider 修复端到端成立**。guest worker 后 exit 1（worker 运行时层面，独立于本修复）。

**浏览器 AE6（GPT 验证官 CDP）**：
- **A DTO 修复 PASS**：历史按钮「会话 N（planner_worker）」、切换、刷新恢复（浏览器实证）。
- **B 统一派题 PASS / E 终态重派新环境 PASS / F 幂等 PASS**（existing:true 不多建，host_owned_assignment=0）。
- **C 运行态 planner 身份 FAIL**：session 4 有 4 planner settled 但 planning_epoch=0；已取消 session 3 规划租约仍有效——取消时 planner 租约未释放、同题重派 ref/租约切换异常。
- **D 取消收敛 FAIL**：物理清理 PASS（env closed/容器网络 absent），但取消后 assignment 仍 running、规划租约仍有效——终态收敛不完整。
- **worker_limit 缺口**：worker_limit=1 实际 guest 起 slot 0/1 两活跃槽（guest 用 manifest slots=2 而非运行 worker_limit）。
- 取消中间文案实际「停止中」（非判据「取消中/清理中」）。

**新发现（待后续轮，独立于激活/provider 修复）**：① 取消时 planner 租约释放 + 同题重派租约/ref 切换；② 取消/executor 终止后 assignment 终态收敛；③ guest 槽位数须受运行 worker_limit 约束（非仅 manifest slots）。这些属取消/收敛/并发约束链路，早前 E2E 未深覆盖。

---

## 第三轮：取消/收敛/worker_limit（设计待 GPT 审查）

### 根因（已核实）
- **C 取消不停 planner**：`requestExecutorRunStop`（[server/isolated_run_dispatch.go:254](../../server/isolated_run_dispatch.go)，调用点 agenthub_sessions.go:166 user_canceled / evaluation.go / timeout）只停 executor+会话+环境，**不调引擎停 planner**。plannerLoop 按 **task** 状态判终态（task=created 非终态），session 取消后 planner 继续跑/续租。`planningLeaseLoop` 退出**不显式释放租约**（靠 TTL 30s 过期，[server/collaborative_engine.go:134](../../server/collaborative_engine.go)）。`engine.started` 按 **task** 去重 → 同题重派 `RunCollaborative` LoadOrStore 已 true 仅 Notify，新 session planner 不起（planning_epoch=0）。
- **D assignment 不收敛**：`RecoverDeadEpoch`（[db/worker_assignments.go:492](../../db/worker_assignments.go)）收敛 assignment→stopped 但**重开 intent→open**（为重启重领），且由 planner 租约循环退出触发。C 不修 planner 不停 → 不触发收敛 → assignment 滞留 running。取消语义应 stop intent 而非重开。
- **worker_limit 未兑现**：`RunStartPayload` **无 WorkerLimit 字段**（[executor/run_protocol.go](../../executor/run_protocol.go)）；guest slots 取 `manifest.Slots`（[executor/builtin_worker_runtime.go:200](../../executor/builtin_worker_runtime.go) → CTF_WORKER_SLOTS → worker.Supervisor）。运行 worker_limit 未传到 guest。

### 修复设计
**U1 取消停 planner + 释放租约**：
- 新增 `Engine.StopCollaborativePlanner(taskID)`：cancel rt.ctx + wg.Wait + `started.Delete(taskID)`，**不设 deleting 标志**（区别于 StopTask 的删除语义），使同题重派可重新 RunCollaborative。
- 新增 `db.ReleasePlanningLease(sessionID, owner)`：`UPDATE collaborative_runs SET planning_owner='', planning_epoch=0, planning_expiry=NULL WHERE session_id=$1 AND planning_owner=$2`。
- `requestExecutorRunStop` 对协作运行（plannerWorkerRun!=nil 或 sess 属协作）：停 planner + 释放租约 + U2 收敛。

**U2 取消终态收敛**：
- 新增 `db.StopCollaborativeRun(sessionID, epoch)`：assignment running/stopping→stopped + 对应 intent→stopped（**不重开**，区别于 RecoverDeadEpoch 的重启重领语义）。
- 取消路径调用，确保 env closed 同时 assignment/intent 终态一致。

**U3 worker_limit 约束 guest 槽位**：
- `RunStartPayload` 加 `WorkerLimit int`；派题/executor run start 从 collaborative_runs.worker_limit 填入。
- builtin runtime guest slots = `min(manifest.Slots, p.WorkerLimit)`（WorkerLimit>0 时）；容器/VM 两路径一致。
- 备选/补充：服务端 ClaimWork 按 worker_limit 拒绝超额 slot（防御 guest 不守约）。**默认 guest slots 约束 + 服务端校验双保险，留 GPT 拍板**。

### 验收
- 新回归：取消协作运行 → planner 停（租约释放 planning_owner=''）+ assignment/intent stopped + env closed；同题重派 → 新 session planning_epoch>0 + planner 起；worker_limit=1 → guest 仅 slot 0（DB worker_assignments distinct slot=1）。
- 浏览器 AE6 C/D 转 PASS；worker_limit 兑现。全量回归绿。

### 开放决策（交 GPT）
1. StopCollaborativePlanner 与 StopTask 边界（deleting 标志）；取消是否复用现有停止机制。
2. 取消收敛 intent 应 stopped 还是 open（重派重领）；与 RecoverDeadEpoch 语义区分。
3. worker_limit 约束放 guest slots / 服务端 claim / 双保险。
4. 取消触发点（requestExecutorRunStop settled vs 发起即停 planner）。

### GPT 审查纠正（APPROVE_WITH_CHANGES，实施须守）
- **D 根因纠正**：planner 租约循环 defer 调的是 `BudgetLedger.RecoverDeadEpoch`（仅回收预算，planner_budget.go:165），**非** `CollabService.RecoverDeadEpoch`（assignment 收敛，worker_collaboration.go:71，生产无调用）。修 C 不自动收敛 D；U2 须显式接取消/executor 退出路径。
- **U1 P1**：① 停止须安全移除旧 runtime（registerTaskRoutines 复用已存在 runtime 不重建 canceled ctx，engine.go:242）；仅 started.Delete 不够。② 停止校验 task+session+epoch+runtime 身份/模式（taskRuntime 无身份字段，需补），防迟到旧 session 取消停掉新 session/误停宿主。③ RunCollaborative 与 Stop 并发须生命周期串行化/停止屏障，wg.Wait 不放阻塞 routine 退出的锁内。④ 共享 deadline coordinator（coordStarted 去重）取消后保留或重建明确。⑤ 不复用 StopTask 全清（暂停/task deadline 等 task 级语义不被会话取消顺手清）。ReleasePlanningLease 匹配 owner+epoch（续租已用），fencing 幂等，旧循环确认退出后再许重激活。
- **U2 P1**：事务化、仅改匹配 session/epoch 活跃 assignment、保留 done/blocked/exhausted、与 CompleteWork 同 assignment 行锁序（完成先提交保留结果，取消先提交迟到完成不改终态）。stopped intent 不阻新 planner 建新意图；重派须证 planner 产可领取 open intent（非仅 epoch>0）。**须覆盖 executor 自发退出/失败落终态路径**（isolated_run_endpoints.go:550），非仅 requestExecutorRunStop。
- **U3 P1**：payload 构造点 isolated_run_endpoints.go:265 按 session 从持久化 collaborative_runs 读 limit（非重试请求值），读失败/builtin limit≤0 fail-closed 不退 manifest 全槽。容器 env+VM 命令+VM forwarder identity 三处同有效槽数。**服务端双保险必需**：ClaimWork 与 ClaimAnyWork 都校验 0≤slot<worker_limit + 防同槽多活跃 assignment。distinct slot=1 不足证只起一槽（空闲二槽可能未领），须 guest 启动/hello 槽数证据。
- **边界**：按**被取消 session 持久化 strategy** 判协作（plannerWorkerRun(taskID) 查的是当前活跃运行非被取消 session），DB 错误不当普通运行。严格限 planner_worker；direct_cli/宿主 StopTask/KTD6/凭据/裁决不变。「禁触引擎本体」收窄为「不改规划/执行/裁决语义，允许本轮明确生命周期修复」。
- **停止时序（决策 4）**：停止请求成功持久化即停规划+禁新 claim，**不等 settled**；assignment 先 stopping、物理停止确认后 stopped（不以逻辑 stopped 伪装物理清理）；env 须 cleanup 证据才 closed；未启动/确定无进程的 settled 分支可直接收敛。NotifyDone 须在取消屏障下避免唤醒旧 planner/旧 session 通知误唤醒新 runtime（mcp_worker.go:236 仅凭 CompleteWork true，幂等重放也返历史 true）。

### 拍板
1. 独立 StopCollaborativePlanner，不复用 StopTask；不设 deleting，但须会话身份+并发停止屏障+安全移除 runtime。
2. 取消 intent=stopped；恢复才 open；新派发由新 planner 建意图。
3. guest 限槽 + 服务端双保险二者都必须；覆盖两 claim + 容器/VM。
4. 停止请求持久化即停规划禁新 claim，不等 settled；assignment stopping→stopped 两阶段。

## 第三轮实施状态（2026-11-24，核心已修+生命周期硬化，P1-A 留单独决策轮）

**已落地并验证（全量回归 db/server/executor 绿，-race 并发 PASS）**：
- **C 取消停 planner+释放租约**：`Engine.StopCollaborativePlanner`（collabMu 身份 fencing、cancel+锁外 wg.Wait、指针比较清理 runtime/started/coordStarted、租约释放入锁原子）；`db.ReleasePlanningLease`（owner+epoch fencing）；requestExecutorRunStop + executor 自发退出两路径接入。
- **D 终态收敛**：`db.StopCollaborativeRun`（session 行锁与 claim 串行，assignment running/stopping→stopped + running intent→stopped 不重开，保留 done/blocked，锁序同 CompleteWork）。
- **worker_limit**：ClaimWork/ClaimAnyWork 校验 slot<worker_limit（ErrWorkerSlotInvalid）+ 同槽活跃防御（ErrWorkerSlotBusy）+ 停止屏障（ErrRunStopping，guard 在幂等重放之后）；RunStartPayload.WorkerLimit 从持久化读 fail-closed；effectiveBuiltinSlots=min(manifest.Slots,worker_limit) 容器/VM 三处。
- **生命周期硬化（GPT P1-B CLOSED）**：collabMu 屏障 + stopping 重试（Run loaded 见 stopping 等待重试不丢启动）；registerTaskRoutines canceled runtime 不复用即新建；retireCollaborativeRuntime 续租失败统一退役；execContextFor parent.Err() 检查（canceled parent 不借活 ctx）；plannerLoop debounce ctx.Done() 退出；Engine.Run 协作分支统一委托 RunCollaborative（消除 goals.go 旁路）；ExplorationStore.guardMu RWMutex（SetPlanningGuard 持写锁排空在途 AddNode）。
- 幂等回归修复：guardClaimSlot 移到 operation_id 幂等块之后（重放返原结果）。

**已知限制 P1-A（GPT 第七审 REJECT → 已于第四轮架构重构根治闭合）**：旧实现用 `t.Store.SetPlanningGuard(...)` 在共享 `Task.Store` 上可变替换守卫，若旧 planner 已进入 `add_intent` 等写工具并在取得 `AddNode` 读锁前挂起，恢复后会读取新 Run 替换后的共享守卫写图；同时还会在停止后把死守卫残留在 `Task.Store` 上，导致同题重派前目标已空时 `activateCollaborativePlanner` 的 `AddGoal` 失败。详见下方第四轮重构。

**测试**：server/collaborative_cancel_test.go（停止释放租约+重派+身份 fencing、收敛不重开、worker_limit 双 claim、同槽 busy、停止屏障、4 goroutine×25 轮真并发 Run/Stop -race）；executor TestEffectiveBuiltinSlots。心跳测试单独 PASS（并发负载下时序 flaky，非回归）。

---

## 第四轮：P1-A 不可变规划运行身份围栏（2026-11-25）

### 根因与全通道审计
旧协作入口调用 `t.Store.SetPlanningGuard(...)` 原地修改共享 `Task.Store.planningGuard`，存在两类结构性缺陷：
1. **读锁前 TOCTOU（P1-A）**：旧运行 planner 已进入写工具（如 `add_intent`）、在进入 DB 写方法前挂起；期间旧运行失租退役、同题新运行替换了 `t.Store.planningGuard`；旧工具恢复后读取到**新运行**的守卫闭包并通过事务校验。
2. **共享句柄污染与旁路通道**：① 停止运行后死守卫残留在 `Task.Store` 上，阻塞重派 bootstrap `AddGoal` 与宿主普通写操作；② `prove_goal`（忽略 `Link`/`SetNodeState` 返回错误）、`goal_met`、`report_finding`（`evidence.Store` 独立事务）、`kill_work`/`steer_work`、`add_task_scope`/`add_company_scope`、模型 runtime 预算记账（动态按 task 查最新 session，旧运行恢复后可能串扣新 session 预算）及 `plannerLoop` / 超时协调器 `runFinalPlannerRound` 判 `done` 路径均未绑定发起 planner 的不可变运行身份。

### 架构重构落点
采用候选方案 (a) **每协作运行派生绑定不可变身份 `(sessionID, planningOwner, epoch)` 的私有能力集**，彻底移除生产路径对共享 `Task.Store.SetPlanningGuard` 的调用：
- **不可变事务级规划守卫**（[db/collaborative_runs.go](../../db/collaborative_runs.go) `CheckPlanningLeaseTx` / `PlanningGuardFor`）：在调用方传入的同一 `*sql.Tx` 中校验 `cr.planning_owner=$2 AND cr.planning_epoch=$3 AND cr.planning_expiry > now() AND s.status IN ('open','awaiting_reply') AND s.lease_epoch=$3`。
- **私有图句柄与全写路径同事务守卫**（[db/exploration.go](../../db/exploration.go)、[db/finding_traffic.go](../../db/finding_traffic.go)、[evidence/store.go](../../evidence/store.go)、[db/task_scope.go](../../db/task_scope.go)、[db/companies.go](../../db/companies.go)、[agent/tools.go](../../agent/tools.go)、[agent/tools_insert.go](../../agent/tools_insert.go)）：
  - `(*ExplorationStore).WithPlanningGuard(g)` 返回共享底层 `*DB` 与 `expID`、但固定携带不可变守卫的新句柄，`Task.Store` 保持无守卫；
  - `AddNode`、`AddIntentWithLineage`（节点+锚点+血缘边单事务原子写入）、`Anchor`、`Link`、`SetNodeState`、`ProveGoal` 全部经 `withGuardedTx` 同事务校验；
  - `proveGoal` 检查 `ProveGoal` 返回错误（失租即报错，不置 `GoalMet`）；`goalMet` 校验 `VerifyPlanningGuard`；
  - `report_finding` 将 `t.ts.CheckPlanningGuard` 注入 `RecordFindingInput.Guard`，在 `evidence.Store.Record` 落盘前及 `RecordFindingTx` 持任务证据锁后同事务校验；
  - `add_task_scope` / `add_company_scope` 经 `AddAgentScopeGuarded` / `UpsertCompanyAndAddScopeGuarded` 同事务校验守卫；各写工具入口同时快速检查 `ctx.Err()`。
- **私有远程控制、模型路由与引擎终局围栏**（[db/worker_assignments.go](../../db/worker_assignments.go)、[server/remote_work_control.go](../../server/remote_work_control.go)、[server/task_llm.go](../../server/task_llm.go)、[server/planner_budget.go](../../server/planner_budget.go)、[server/collaborative_engine.go](../../server/collaborative_engine.go)、[server/engine.go](../../server/engine.go)、[server/engine_timeout.go](../../server/engine_timeout.go)）：
  - `NewGuardedRemoteWorkControl` 走 `SetWorkControlGuarded` / `SteerNoteAndControlGuarded`，同一事务先验规划租约再写 steer fact 或置 `stopping`；
  - `Server.collaborativePlannerFor(t, ref, owner)` 为单次协作运行构造不入 `s.taskAgents` 缓存的私有 `*agent.Planner`，其 `taskLLMRuntime` 固定绑定 `collabRef` + `planningOwner`——调用模型与预算预留只针对本 `(sessionID, epoch)` 且校验租约仍有效，绝不串读或借扣同题后续新运行；
  - `startCollaborativePlanner` 构造 `collaborativePlannerScope` 传给 `plannerLoopWithScope` 与 `startDeadlineCoordinatorWithScope`（并挂入 `rt.collabScope` 覆盖建题期预启的超时协调器）；`goalless` 与 `met` 落 `done` 前二次校验 `store.VerifyPlanningGuard()`。

### 验证证据
- [db/planning_guard_test.go](../../db/planning_guard_test.go) `TestWithPlanningGuardImmutableIsolation`：旧句柄失租且同题新运行取得新租约并派生新句柄后，旧句柄全部图/证据/范围写入均返回 `ErrRunStopped`，新句柄与基础 `ExplorationStore` 正常可写。
- [server/collaborative_fencing_test.go](../../server/collaborative_fencing_test.go)：
  - `TestStalePlannerInFlightAddIntentPausedBeforeAddNodeRejectedAfterNewRun`（`-race`）：确定性钩子将 Run 1 planner 挂起在 `add_intent` 工具内、`AddIntentWithLineage` 取锁/开事务前 → Run 1 租约过期并由心跳自动退役 → 同题重派 Run 2 取得新租约并成功写入 `fresh-run2-intent` → 放行旧 Run 1 工具：旧写入确定性拒绝（0 条入图），且 Run 2 预算账本零串扣；
  - `TestRedispatchBootstrapGoalSucceedsAfterPreviousCollaborativeStop`（`-race`）：停止协作运行并删空旧目标后，同题重派 bootstrap `AddGoal` 不再受残留死守卫影响；
  - `TestStaleCollaborativeCapabilitiesCannotMutateGoalFindingOrWorkControl`（`-race`）：覆盖同会话租约被接管与跨会话重派两场景，`prove_goal`/`goal_met`/`report_finding`/`kill_work`/`steer_work`/`add_task_scope` 与模型调用全部 fail-closed。