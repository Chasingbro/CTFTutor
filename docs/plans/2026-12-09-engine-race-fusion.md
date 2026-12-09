# 内置引擎底座 × 多路赛马融合实施计划

状态：实施中（2026-12-09）

## 1. 目标与核心决策

以内置 `Engine`（`server/engine.go` + `agent/` + Postgres 情报图 + SSE + Docker/OpenVPN 容器池）为唯一持久化运行时，将多路赛马能力内嵌为原生调度模式，退役独立内存赛马栈（`server/engine_race_api.go`）：

1. **唯一运行时**：赛马组（`RaceGroup`）持久化在 `exploration_nodes` 与 `race_groups` 中，重启不丢状态，原生复用 SSE、Pause/Resume、Docker L3 透明路由与 Trace 导出。
2. **按题局部共享黑板**：中难题先跑 L1 侦察底座产出本题目已证实线索，再分叉为多路赛马分支。同题分支（相同 `challenge_key`）共享 `confirmed` 线索与 `dismissed` 死路，私有 `hypothesis` 按 `branch_id` 隔离互不污染。
3. **统一分级调度与槽位仲裁**：单题页支持 1~3 路手动赛马；无人评测共享全局并发上限 $N$（优先保横向题数，仅在空闲槽位或中难题卡死升级时借用槽位在同一容器租约上分裂第 2 路异构 Worker）。
4. **异构策略 + 轻量停滞反思**：内置 4 套策略模板（`hypothesis_first` / `deep_analysis` / `waf_protocol` / `scout_recon`），支持可选分支级 `llm_profile_id` 路由；Worker 内嵌停滞检测，首次停滞注入 1 次强制反思/换路，再停滞则 `exhausted` 并交由调度器分裂补路（抛弃重型 `SearchTree` 快照回滚）。
5. **确定性早停与 Flag 观察窗**：确定性探针或平台 `submit=true` 立即取消同 `race_group_id` 兄弟分支（标记 `race_lost`）；无自动校验单题进入候选 Flag 观察窗（默认 45s，支持采纳早停 / 采纳续找 / 驳回并回灌反馈）。
6. **4 层人工切入**：黑板级（人工线索/标死路/批注）、分支级实时插话（`POST /api/tasks/{id}/intents/{iid}/steer`）、调度级（`POST /api/tasks/{id}/race-groups/{gid}/fork` 追加人工分支 + 单路启停）、裁决级（Flag 观察窗 + 主 Agent 对话）。
7. **目标大框情报图与进度会话树**：前端移除独立「赛马」Tab；情报图按 `challenge_key`/目标聚合为可折叠大框容器，框内 L1 底座 + 各分支水平向右延伸；左侧会话列表按目标/`RaceGroup` 二级分组展示每个 Worker 策略、进度条与最新动作。

## 2. 分阶段实施落点

- **P1 · 数据与黑板/Worker 底座**：
  - `db/schema.sql`、`db/exploration.go`：`exploration_nodes` 幂等增加 `challenge_key`、`race_group_id`、`branch_id`、`strategy`、`llm_profile_id`、`turn_used`、`turn_budget`、`reflection_count`、`latest_action`；新增 `race_groups` 表持久化赛马组配置、候选 Flag 池与观察窗状态。
  - `agent/strategies.go`、`agent/tools.go`、`agent/worker.go`：策略模板、按 `challenge_key`/`branch_id` 隔离读取黑板、实时 `Steer` 消息注入与轻量停滞反思钩子。
  - `server/engine.go`、`server/server.go`：分支级 `llm_profile_id` 路由、运行中 Worker `Steer` 队列、图谱/意图接口输出分组与进度字段。
- **P2 · RaceCoordinator 统一编排与 API 收口**：
  - `server/race_coordinator.go`、`server/unified_dispatch_api.go`、`server/benchmark_scheduler.go`：L1→分叉编排、统一 `POST /api/tasks/{id}/dispatch`、`GET /api/tasks/{id}/race-groups`、`POST /api/tasks/{id}/race-groups/{gid}/fork`、`POST /api/tasks/{id}/race-groups/{gid}/flag-decision`、`POST /api/tasks/{id}/intents/{iid}/steer`、探针/submit 命中早停兄弟分支、空闲槽位借用升级。
- **P3 · 目标大框情报图、进度会话树与旧栈退役**：
  - `web/src/components/ctf/intel-graph-workbench.tsx`：目标大框分组容器（折叠/展开）、L1 底座 + 分支水平向右延伸布局、框内快速注入线索/追加分支。
  - `web/src/app/(main)/ctf/challenges/detail/`：移除独立「赛马」Tab，在「运行」Tab 落地「单路 / 2路 / 3路赛马」快捷启动条、目标→Worker 进度树、运行中实时插话框与 Flag 观察窗。
  - 退役并删除 `server/engine_race_api.go` 及前端旧 `race` Tab 死代码。
