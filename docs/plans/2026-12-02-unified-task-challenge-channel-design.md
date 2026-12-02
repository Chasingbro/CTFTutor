---
title: 题库与任务页融合及 LLM/外接 CLI 统一任务通道设计
type: design
date: 2026-12-02
status: reviewed-v2
---

# 题库与任务页融合及 LLM / 外接 CLI 统一任务通道

> 本文件是 v2 定稿（已吸收 Qoder CLI / `GPT-6.2 Astra` 独立评审意见），在当前分支 `fix/dispatch-selfcheck-unified-challenges`（工作树 `D:\_Project\_worktrees\ctftutor-dispatch-ux-fixes`）直接落地。指导模式（`coach`）与传统 `pentest` 权限边界保持不变。

## 1. 核心架构决策（吸收 GPT P0 评审修订）

1. **页面融合，执行权限与准入权威不混用（回应 P0-1 & P0-2）**：
   - **不额外构造绕过既有锁与鉴权的统一写包装接口**；后端继续以三个既有端点为各自唯一的事务准入权威：
     - 内置 LLM 引擎：`POST /api/tasks/{id}/start`（沿用 `isChallengeManager` + `dispatchLocks` + `ensureChallengeScope`，新增 **LLM 就绪预检**与**活跃 `agent_sessions` 互斥检查**，不再静默 `engine idle` 卡住）；
     - 外接 CLI：`POST /api/agenthub/dispatch`（沿用 `requireOwner` + `AdmitCLIRun` DB 任务行锁）；
     - 协作隔离：`POST /api/tasks/{id}/solve-runs`（沿用 `isChallengeManager` + `AdmitSolveRun` DB 任务行锁）。
   - 这样彻底避免“外层持 `dispatchLocks` 再嵌套调旧 handler 自锁”以及“把 `tasks.owner_id` 误当成外部执行器授权导致 trainee 纵向越权”两类 P0 风险。
2. **停止动作绑定明确对象与动作，绝不猜测“停止当前运行”（回应 P0-3）**：
   - 暂停内置引擎：`POST /api/tasks/{id}/control { action: "pause" }`（恢复为 `resume`）；
   - 取消指定外接/协作会话：`POST /api/agenthub/sessions/{session_id}/cancel`（按不可变 `session_id` 精准取消，重复点击仅作用于原会话，隔离运行内部仍走 `requestExecutorRunStop`，确认退出前不提前放租约）。
   - 前端按实际语义分别展示「暂停内置引擎」「恢复运行」或「停止会话 #N」，不使用混合按钮。
3. **只读统一运行态投影 `GET /api/tasks/{id}/runs/status`（回应 P1）**：
   - 严格校验 `canAccessTask`（越权 404）；
   - 明确区分 `current_occupant`（当前正在占用本题的运行：内置引擎运行中或活跃 `open`/`awaiting_reply` 会话 + 精确 `session_id`）、`latest_terminal`（最近终态记录）与 `allowed_actions`（针对**当前调用者角色**分别计算可执行动作）；
   - LLM 就绪态按任务实际解析链路（`task_llm_profiles` → 全局激活 `llm_profiles` → 引擎内存已配置 provider）判定，不发起上游网络调用。
4. **前端单活动流观察区，按需挂载不抢焦点（回应 P1）**：
   - 在 `/ctf/challenges/detail` 的「执行」Tab 融合：**3 后端合一派发面板**（`builtin_llm` / `direct_cli` / `planner_worker`）+ **单活动流观察区**（子标签切换「内置 LLM 实时流（复用 `SessionsTab`）」与「外接 CLI 会话流（复用 `TaskExecutionPanel`）」）；
   - 只挂载当前可见的子标签视图，切换即卸载旧流释放 SSE；用户手动切换子标签后，状态刷新不抢焦点。
5. **列表融合与旧路由平滑兼容**：
   - `/ctf/challenges` 升级为「题库与任务」主入口，支持切换显示 `pentest` 任务，列表复用 `GET /api/tasks` 汇总状态（不逐行建 SSE）；
   - `/function/tasks` 与 `/function/tasks/detail` 保留兼容，并在顶部提供前往统一「题库与任务」工作台的引导横幅。

## 2. 本分支实施清单

- **后端**：
  - [server/challenge_dispatch.go](../../server/challenge_dispatch.go)：`startTask` 在启动内置引擎前补齐 LLM 就绪预检与活跃 `agent_sessions` 互斥检查（返回明确 400/409 中文原因）；
  - [server/unified_run_status_api.go](../../server/unified_run_status_api.go) + [server/server.go](../../server/server.go)：新增只读 `GET /api/tasks/{id}/runs/status`。
- **前端**：
  - [web/src/components/ctf/solve-dispatch-panel.tsx](../../web/src/components/ctf/solve-dispatch-panel.tsx)：支持 `builtin_llm` / `direct_cli` / `planner_worker` 三后端合一派发；
  - [web/src/components/ctf/solve-run-section.tsx](../../web/src/components/ctf/solve-run-section.tsx)：接入 `runs/status`、精准动作按钮（暂停/恢复内置引擎、终止指定 `session_id`）、以及按需挂载的「内置 LLM 实时流 / 外接 CLI 会话流」单活动流观察区；
  - [web/src/app/(main)/ctf/challenges/detail/page.tsx](../../web/src/app/(main)/ctf/challenges/detail/page.tsx)：透传 `initialSessionId` 与 `mode` 给 `SolveRunSection`；
  - [web/src/app/(main)/ctf/challenges/page.tsx](../../web/src/app/(main)/ctf/challenges/page.tsx)：支持切换含 `pentest` 任务，完整融合任务列表；
  - [web/src/app/(main)/function/tasks/page.tsx](../../web/src/app/(main)/function/tasks/page.tsx) & [detail/page.tsx](../../web/src/app/(main)/function/tasks/detail/page.tsx)：顶部添加融合引导横幅。

## 3. 独立评审记录（2026-12-02，Qoder CLI / `GPT-6.2 Astra`）

- 指出 v1 草案三项 P0（统一写入口以 `owner_id` 替代 `requireOwner` 构成纵向越权；`dispatchLocks` 嵌套旧 handler 存在自锁与双跑缺口；无 `run_id` 的统一停止存在误停风险）及四项 P1（按任务解析 LLM 就绪、区分当前占用与历史终态、按需挂载避免双 SSE 与抢焦点、补齐并发/权限测试）。v2 已全部吸收修订。
