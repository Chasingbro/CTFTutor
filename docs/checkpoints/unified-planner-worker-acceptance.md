# 统一解题（planner_worker）验收 checkpoint

> 状态：U1–U7 核心落地 + U8 确定性验收绿 + 真实容器批次（容器隔离/协作平台层/builtin guest/双 slot/双厂商）PASS + 真实 VM fixture 三场景 PASS；浏览器/付费批次待授权。
> 分支 `feat/isolated-planner-worker`（基线 master `6837b83`）已合并 master `208e478`（隔离树合并解 3 文档冲突，全量回归绿；未 push）。
> 计划书：[2026-11-23-1010-feat-isolated-planner-worker-plan.md](../plans/2026-11-23-1010-feat-isolated-planner-worker-plan.md)。

## 实施落点（U1–U7）

| 单元 | 落点 | 状态 |
|---|---|---|
| U1 统一准入 | db/schema.sql 四表 + evaluation_batches 列；db/collaborative_runs.go；server/solve_run_admission.go；worker_capability.go；三派题入口 + 评测委托 | done |
| U2 fencing 数据服务 | db/worker_assignments.go（领取行锁/代次/operation 幂等/控制停止/跨运行回收）；worker_records.go（RecordFact/RecordFinding flag 真探针/RecordAssets/查询投影）；server/worker_collaboration.go | done |
| U3 协作 MCP | executor/capabilities.go 九工具 registry；server/mcp_worker.go（aud=mcp_worker）；executor CollabMCP；capability 装配 | done |
| U4 模型中继 + 预算 | executor/model_protocol.go DTO；db/run_model_calls.go BudgetLedger；server/worker_model_relay.go（Complete+Stream）；budget_provider.go | done |
| U5 独立 worker | worker/relay_provider.go（HTTP+stdio）；mcp_client.go；core.go（agentcore db-free）；runtime.go Supervisor；cmd/ctftutor-worker | done |
| U6 executor + 双后端 | executor/worker_transport.go（KTD6 帧管道）；builtin_worker_runtime.go；container_worker.go builtin 启动；vm_runtime/vm_ssh builtin（无 3425）；serve.go 三门禁；Dockerfile 固定二进制 | done |
| U7 planner 协调 + UI | server/collaborative_engine.go（planner-only/规划租约心跳/远程 control/禁 cold compactor）；remote_work_control.go；planner_budget.go（C3）；collaborative_run_api.go；前端 solve-run-state/dispatch-panel/run-panel/section + 执行 tab 接线；评测取消/超时接 executor stop；规划写入事务级守卫；启动孤儿扫描 | done |

## 确定性验收（离线，独立库）

- 全量回归绿（新库 `ctftutor_u8_reg2_test`，trust 仅回环）：db 91.9s / server 348.8s / executor 19.7s / agent / probe / score / coach / report 均 ok，无 FAIL。
- 关键用例：AE1 领取单赢家并发、operation 幂等/异正文冲突、代次 fencing、跨题拒绝、取消竞态、跨运行回收；flag finding 真探针；预算两 slot 抢最后额度/断流保留/宽限回收/coach 排除；planner-only 零宿主 worker；KTD8 协作 planner 宿主-free；stdio 帧管道端到端（guest claim+模型 Complete 无 HTTP）。
- verify 静态门禁：`node scripts/verify-collaborative-worker.mjs` → **15 PASS / 0 FAIL**（协作 API/builtin runtime/guest db-free/镜像固定二进制/KTD8/KTD6 控制车道/C3 回收/E2E 门禁）。
- 前端：tsc --noEmit 0 错；改动文件 biome 0 错；solve-run-state node:test 9 PASS。
- 文档门禁：`node scripts/check-docs.mjs` errors=0；doc-keeper lint 0/0。

## 隔离合规（GPT 验证官审查）

- 4 项 critical 已闭合：C1 guest stdio 管道（生产容器启动路径 + 无 HTTP 出站）；C2 领取 expiry fencing（含 WorkerFence 只读路径）；C3 断流保留预留 + 宽限/孤儿回收 + 预算错误不误重试；C4 complete operation_id 幂等（行锁先于幂等查询，并发重放串行化）。
- guest 二进制依赖图仅 executor+worker，无 db/server/agent。

## 真实容器批次（2026-11-24 用户授权，已跑）

- **容器隔离后端**（`CTF_CONTAINER_LOOP_E2E=1`，独立库）：correct=done / wrong=failed / cancel=canceled，各环境 closed、`container=absent network=absent`，3 PASS。
- **协作平台层生命周期**（`CTF_COLLAB_LOOP_E2E=1`）：correct/wrong/cancel 派题→run-state 投影→取消→清理，3 PASS。
- **真实 builtin_worker guest 容器闭环**（`CTF_COLLAB_BUILTIN_E2E=1`，镜像 `ctftutor-worker:u8`）：平台派题 planner_worker→签发 aud 分离 MCP/模型能力→builtin runtime 起真容器（固定二进制 stdio 模式）→guest 经真 `/mcp/worker` 领取意图（assignment 落库）→调模型中继（fake provider）→complete→`container=absent network=absent`，**PASS**，握手 ready=true，无容器/网络残留。guest 无 HTTP 出站（KTD6 stdio 管道）。idle guest 由 ctx 超时收尾（exit=137，预期）。

## 双 slot / 双厂商批次（2026-11-24 用户授权，已跑）

- **双 slot 同环境并发**（`CTF_COLLAB_DUALSLOT_E2E=1`，AE1）：单容器两 worker 各领一意图，intentA/intentB 各单赢家（assignment=1），`distinctSlots=2`，能力令牌绑定运行、slot 由 guest 帧经 `X-CTF-Worker-Slot` 推导，**PASS**。
- **双厂商独立 profile**（`CTF_COLLAB_DUALVENDOR_E2E=1`，AE2）：中继按 worker 快照 profile B 路由、planner profile A 独立，profile 配置摘要轮换检查生效，原始 key 不入 guest，**PASS**。
- 多 slot 修复落点：`executor/worker_transport.go`（forwarder 注入帧 slot ctx + 中继发 `X-CTF-Worker-Slot`）、`server/mcp_worker.go`/`worker_model_relay.go`（读 header 覆盖 cap.Slot）。

## 真实 VM 复验（2026-11-24 用户授权，已跑）

- **VM fixture 三场景**（`CTF_VM_LOOP_E2E=1`，独立库 `ctftutor_u8_vm_test`，policy `u10-local-fixture-40g`，基础盘 `E:/linux-worker-sealed.vhdx`）：correct=done / wrong=failed / cancel=canceled，各环境 closed、`vm_state=absent workspace_state=removed`，**3 PASS**（correct 438.79s / wrong 429.77s / cancel 422.31s，总 1290.88s）。cancel 由运行中 worker waiting 事件触发平台取消，exit=-1 canceled=true（预期）。
- **排障根因**：首轮 prepare 6.35s 快速失败 `get-vhdx-digest.ps1`，因 `defaultHyperVScriptDir()` 返回相对路径 `deploy/executor/vm/scripts`，`go test ./server/` 从 `server/` 解析到不存在目录。设 `CTF_EXECUTOR_VM_SCRIPTS=<绝对脚本目录>` 后 prepare 成功；基础盘 digest 实测 `sha256:8229327a…` 与 policy 一致。每场景重算 15.7GB digest（I/O 密集，~2–5min）。
- VM builtin（镜像内 worker）仍需基础盘装 worker 二进制（待办）；本轮为 fixture worker 复验 host pin/seed/差分盘/无 3425 出口。

## 待授权批次（not_run）

- 双厂商付费批次（厂商/profile/次数/时限/费用范围另授）。
- 独立浏览器统一派题/查看/取消/清理。
- 执行器重启孤儿容器/VM 按 label 对账；pids-limit 实测调参；VM 基础盘装 worker 二进制。

## 已知预存在失败（与本轮无关）

- `agent/TestGraphOverviewExpandsAssociatedCompanyScope`：全新库可复现，上游继承陈旧测试，记录不修。