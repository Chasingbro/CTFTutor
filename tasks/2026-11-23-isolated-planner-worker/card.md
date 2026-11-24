---
title: 平台 Planner 与隔离 Worker 统一解题
status: done
date: 2026-11-23
branch: feat/isolated-planner-worker
baseline: master 6837b83
plan: docs/plans/2026-11-23-1010-feat-isolated-planner-worker-plan.md
---

# 任务卡：统一解题（planner_worker / direct_cli）

计划书为唯一设计 owner；本卡只记执行状态与步骤，不复制设计。

## 执行波次（单写者，合同先行）

| 波次 | 单元 | 状态 | 并行 |
|---|---|---|---|
| W1 | U1 统一准入 + 角色快照 + schema/DTO/capability 冻结 | done | 独占 |
| W2 | U2 fencing 意图/证据服务 | done | 独占 |
| W3 | U3 协作 MCP（done）∥ U4 模型中继/预算（done） | done | 唯一并行对（文件不相交） |
| W4 | U5 独立 worker 运行时（核心 done） | done | 独占 |
| W5 | U6 executor + 双后端环境（核心 done） | done | 独占 |
| W6 | U7 planner 协调 + 统一 UI（核心 done） | done | 独占 |
| W7 | U8 独立验收 + 文档（确定性 done） | done | 独占 + 只读 reviewer |

## 验证基线

- 独立测试 PG：`ctftutor-planner-worker-pg`（trust、仅回环、随机宿主端口），库名含 `_test`。
- 每包每次验证新建独立库；db/server 同一时刻只允许一个会话跑。
- 门禁：`go test`（真库分列 PASS/FAIL/SKIP，全 SKIP 不算过）、`node scripts/check-docs.mjs`、doc-keeper lint。
- 真实容器/VM/双厂商/付费批次：逐次另授，本卡不预支。

## 当前步骤

- **W1/U1 done**（主会话实现，执行档子 agent 通道两次 ECONNRESET 不可靠）：
  - schema 四表 + evaluation_batches 列（幂等验证，6429a22）
  - 协议常量 + builtin_worker + model capability 槽 + WorkerCapability 签发校验
  - CollaborativeRun + 规划租约 DB 层（CAS 测试 PASS）
  - AdmitSolveRun 统一准入（blocked 零 spawn / 幂等 / 同题互斥，a5848e8）
  - 三派题入口 + 评测启动委托 AdmitSolveRun，AE6 并发真库测试 PASS（2db9fc1）
  - 全量回归绿：db 90.7s / server 280s / executor / probe / score / coach / report 均 ok。
  - 注：builtin_worker 运行时实现属 U5/U6；planner-only 引擎与评测取消/超时接线属 U7。
- **W2/U2 done**：fencing DB 层（领取行锁/代次/operation 幂等/控制停止/跨运行回收）+ CollabService 服务面 + RecordFact/RecordFinding（flag 真探针）/RecordAssets + GetWorkContext/ListAssets/GetFinding allowlist 投影。RecordFact 行锁加固。提交 b6fbae3/c0e661c/f7f406a/8021abd。
- **W3/U3 done**：executor.CollabTools 九工具单一 registry + /mcp/worker 端点（aud=mcp_worker 鉴权，与旧 agent/模型/设备 token 隔离）+ 九 handler 薄封装 CollabService + CollabMCP executor 中继 + planner_worker capability 装配。旧七工具对协作 capability 不可见。提交 8cf183a + 装配。全量 db+server 回归绿。
- **子 agent 通道**：U2 派发成功；U3 派发 ECONNRESET，主会话接手实现（如实记录）。
- **W3/U4 done**：
  - 版本化模型 DTO（严格解码拒 URL/key/headers/profile 覆盖、seq 单调、帧上限）+ BudgetLedger（Reserve/Settle/Release/死 epoch 回收、call_id 幂等）——子 agent，14 测试（e1dbb2b）。
  - /worker/model 中继 Complete + Stream（SSE）路径：aud=worker_model 鉴权 + U2 领取 fencing + profile 轮换摘要检查 + 逐 attempt 预算 + collabProviderForProfile（三层重试负值关闭）+ 真实 adapter 调 fake provider 回传 DTO 不执行工具 + 结算/取消上游。
  - planner 预算 decorator（WrapPlannerBudget）：goals/critic/压缩计入本轮账（role=planner/slot=-1），coach/kb-extract 不包装不计入；预算耗尽拒绝。
  - 测试 PASS（Complete/Stream/轮换/代次/decorator 记账/耗尽/coach 排除），全量 db+server+executor 回归绿。
  - 注：decorator 接入 planner-only 引擎属 U7；真实双厂商互通属 U8 授权批次。
- **W4/U5 核心 done**（db-free guest worker，复用 norma agentcore 同一 SDK 框架）：
  - worker/relay_provider.go：RelayProvider 实现 llm.Provider，经 U4 DTO 调 /worker/model（Complete+Stream/SSE），不持 key/URL/profile。
  - worker/mcp_client.go：guest 协作客户端经 executor.CollabMCP 调九工具（db-free Assignment 投影）。
  - worker/core.go：RunIntent 完整 LLM—工具循环（agentcore + tool.DefaultTools 沙箱本地工具，不经 AugmentTools），SDK compaction，终态原因/错误回传。
  - db.ClaimAnyWork（intent_id=0 领任一 open 意图，空队列 wait）+ handler。
  - worker/runtime.go：Supervisor 固定 slots，claim→循环→complete→再 claim，idle 等待不提前退出；cmd/ctftutor-worker 二进制（env 握手）。
  - db-free 审计：guest 二进制仅依赖 executor+worker，无 db/server/agent。测试 PASS（RelayProvider/MCP/core/supervisor 集成），全量回归绿。
  - 待 refinement：宿主 agent/worker.go 抽核心共享（现宿主循环保留原行为）、双 slot 同环境并发/进程组回收/compaction 不丢 mandate 测试、构建 manifest（U6）。
- **W5/U6 进行中**：
  - ✅ executor/worker_transport.go：KTD6 stdio 帧协议（类型化帧/单调 seq/控制-bulk 双车道/字节上限/严格解码）+ PlatformRelay/WorkerForwarder/StdioWorker。帧测试 PASS。
  - ✅ builtin 容器脚手架：BuiltinWorkerEnv 握手 + 受信 base-url/token 校验 + WorkerRuntimeBuiltin（container_worker.go）。
  - ✅ **GPT 验证官隔离审查（FAIL verdict）4 项 critical 已修 3**（463999a）：
    - C2 领取 expiry fencing（ValidateWork/RenewWork/lockWorkerAssignment 查 expiry>now + session 活跃；修 RenewWork 占位符潜 bug）。
    - C3 断流/取消/无 usage/上游失败保留预留，加 ReleaseStaleReserved 宽限回收（不立即释放防超发）。
    - C4 complete_intent operation_id 幂等 + summary 落库。
    - 回归测试 PASS，db+server 全量绿。
  - ✅ **C1 已修**（4bdeda7）：guest 隔离路径不再走 HTTP——worker.StdioRelayProvider/StdioCollabClient 经 StdioWorker 帧管道；Supervisor 传输无关（TransportFor/ProviderFor 按 slot 工厂）；cmd/ctftutor-worker stdio 模式（CTF_WORKER_TRANSPORT=stdio）握手后经 stdin/stdout 运行，guest 不持 URL/平台 token/key。修 forwarder hello_ack 回显 frame.ID bug。端到端测试 PASS（guest claim+模型 Complete 经帧管道，无 HTTP）。
  - **GPT 4 项 critical 代码层处理 + 深层缺口修复**（f72e158）：C2 WorkerFence 补 expiry；C3 Complete 无 usage 保留预留不零结算；C4 CompleteWork 行锁先于幂等查询（并发重放串行化，8 协程测试 PASS）。db+server 全量绿。
  - ✅ **C1 生产容器启动路径已建**（b8f82d6，子 agent 实现 + 主控核实/清死代码）：builtin 以固定二进制作 entrypoint（无 node/脚本挂载），只注入 CTF_WORKER_TRANSPORT=stdio + session/epoch/slots（URL/令牌留 executor 侧 PlatformRelay），保留全部硬化，pids-limit 128；Run 接 WorkerForwarder.Serve（OnReady 握手后上报）；builtin 校验拒绝非法二进制/env、禁客户端脚本/网络/model-endpoint、不接 model-forward。离线 argv/env 合同测试 PASS（executor 184 PASS）。
  - ✅ **serve 入口 + VM 路径 + Dockerfile 已建**（ceea6dc，GLM-5.3-Flash 回退档实现，DeepSeek 断流后）：serve.go -runtime-kind builtin_worker -worker-manifest 三门禁（策略启用→清单装载+策略登记一致→设备凭据），fixture-only 默认守卫不变；builtin_worker_runtime.go（BuiltinWorkerManifest 严格 YAML + Policy.CheckBuiltinManifest + 容器/VM 装配 + Ready 接 loop RunReady + 清理证据熔断）；VM builtin 用 configureNetwork（forwardPort=0 无 3425）+ SSH 长驻 stdio 接 WorkerForwarder + host pin/seed/差分盘，无 fixture seed；Dockerfile 多阶段 golang:1.26 静态编译 cmd/ctftutor-worker → /opt/ctftutor/ctftutor-worker（root 0555）。离线合同测试 211 PASS。
  - ⏳ 残留（小项/真实验收）：执行器重启按 label 对账孤儿容器/VM；pids-limit 实测调参；VM 基础盘装 worker 二进制；C3 生产周期预算回收调用点（U7）；guest Bash HTTP 出站需隔离层网络强制（真实验收）；docs/architecture 同步。
  - 真实容器/VM/付费模型/镜像构建验收属授权批次，未跑（GPT 审查亦 not_run）。
- **W6/U7 进行中**（大集成单元，子 agent 长任务 DeepSeek/GLM 均断流，主会话分块实现）：
  - ✅ 远程 work control（5db0b6b）：RemoteWorkControl Kill/Steer 经 U2 SetWorkControl 远程化。
  - ✅ planner-only 引擎（0cdedb9，GLM 档）：协作模式零宿主 worker（workers=0）+ 规划租约取/5s 心跳续租（续租失败自我围栏）+ 远程 control 接线 + 协作禁 cold compactor + restore 跳过隔离任务 + 丢弃宿主缓存 bundle。7 测试 PASS。
  - ✅ KTD8/R6 planner 工具限制：协作 planner 只用 PlannerTools() 领域工具，剔除宿主 Bash/Read/Write/WebFetch 与 MCP/skills 扩展。测试断言宿主-free。
  - ✅ C3 闭合（95d87cd，GLM 档）：WrapPlannerBudget 接生产协作 planner（planner/goals 计入，coach/kb-extract/mainagent 排除）；planningLeaseLoop 心跳周期回收（宽限 2×调用超时）+ 退出回收终态孤儿；预算耗尽/停止/轮换不误重试。6 测试 PASS，server 全量绿。
  - ✅ 后端协作 API（7980ab7）：POST /tasks/{id}/solve-runs 派题（planner_worker + 双 profile + worker 数 + 预算）+ GET run-state allowlist 投影（run/environment/assignments/events role/slot/intent/model/seq）+ 列表。4 测试 PASS。
  - ✅ 前端 UI（2f7c183/8e63397 + 接线）：solve-run-state.ts 投影模块（9 测试）+ solve-dispatch-panel.tsx 统一派题面板 + solve-run-panel.tsx 运行态展示（时间线徽标/过滤/环境文案/取消/暂停确认/cleanup_failed 阻断）+ solve-run-section.tsx 接入题目详情执行 tab。tsc/biome 全清。
  - ✅ U7 小项补齐（25f887a）：评测取消/超时接 requestExecutorRunStop；ExplorationStore.SetPlanningGuard 事务级租约守卫（startCollaborativePlanner 接线）；BudgetLedger.RecoverOrphanReservations 启动扫描（restoreTaskRuntimes 调用）。测试 PASS。
- **W7/U8 确定性验收 done**：
  - 全量回归绿（新库）：db/server/executor/agent/probe/score/coach/report 均 ok。
  - server/collaborative_loop_e2e_test.go（opt-in CTF_COLLAB_LOOP_E2E=1，AE4/AE6 平台层生命周期）+ scripts/verify-collaborative-worker.mjs（静态门禁 14 PASS / 0 FAIL）。
  - 验收 checkpoint：docs/checkpoints/unified-planner-worker-acceptance.md（已登记 docs/index.md）；architecture.md 协作行；GPT 隔离 4 critical 闭合。
  - ⏳ 待授权批次（not_run）：真实容器 guest 闭环（AE1–AE3/AE5 双 slot/双厂商/probe）、真实 VM 复验、双厂商付费、独立浏览器；执行器重启孤儿对账、pids 实测、VM 基础盘装二进制。
  - 注：agent/TestGraphOverviewExpandsAssociatedCompanyScope 预存在失败（与本块无关）。
- **子 agent 通道**：U2/U4/U5 基础层派发成功；U3/U6 构建派发 ECONNRESET 主会话接手；**隔离验收交 GPT 验证官**（已出 FAIL verdict + 4 critical，如实记录）。
- 测试 PG：ctftutor-planner-worker-pg（trust，Docker 重启后端口 18971）；U1–U4 用库 ctftutor_u1/u2/u3/u4_*_test。

## 授权边界

- 已授权：开分支、本地提交（不 push）、独立测试库、纯平台侧编码与单测、真实容器/双 slot/双厂商/VM fixture 批次、合并 master。
- 未授权：push/发布、网络变更、重启、双厂商付费批次、独立浏览器批次。

## 收尾（2026-11-24）

- 真实批次 PASS：容器隔离/协作平台层/builtin guest 闭环、双 slot 单赢家（AE1）、双厂商独立 profile（AE2）、VM fixture correct/wrong/cancel（根因 `CTF_EXECUTOR_VM_SCRIPTS` 相对路径，设绝对脚本目录后通过）。verify 15 PASS。
- 合并：隔离树（detached master `7def907`）merge 分支解 3 文档冲突（PROJECT_STATE/index/plan），合并树全量回归绿（db 129.7s/server 459.3s）+ tsc 0 错 + 前端 9 PASS，合并提交 `208e478` 快进 master。主树另一会话平台账号/VPN 未提交改动完整保留（25 修改 + 9 untracked），schema.sql/platform_api.go 重叠留其自行 reconcile。未 push。

## 协作约定

- 实现者（general-purpose）→ 验证官 → 只读 reviewer → 原实现者修正 → 主控集成。
- 冲突由主控裁决；发现他树活跃文件重叠先停手报告。
- 子 agent 模型按用户级配置（执行 DeepSeek-V4.1-Flash / 审查 GPT-6.1-Sol / 规划 Qwen4-Max，走 Magpie）；不可用则继承并如实报告。