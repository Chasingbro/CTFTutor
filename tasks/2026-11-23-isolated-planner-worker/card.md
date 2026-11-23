---
title: 平台 Planner 与隔离 Worker 统一解题
status: active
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
| W3 | U3 协作 MCP（done）∥ U4 模型中继/预算（planned） | active | 唯一并行对（文件不相交） |
| W4 | U5 独立 worker 运行时 | planned | 独占 |
| W5 | U6 executor + 双后端环境 | planned | 独占 |
| W6 | U7 planner 协调 + 统一 UI + 评测接线 | planned | 独占 |
| W7 | U8 独立验收 + 文档 | planned | 独占 + 只读 reviewer |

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
- **下一步 W3/U4**：模型中继 + 逐 attempt 预算（私有 completion DTO、三层重试关闭、预算预留/结算/回收）。
- 测试 PG：ctftutor-planner-worker-pg @ 127.0.0.1:31470（trust）；U1/U2/U3 用库 ctftutor_u1/u2/u3_*_test。

## 授权边界

- 已授权：开分支、本地提交（不 push）、独立测试库、纯平台侧编码与单测。
- 未授权：push/合并/发布、真实容器/VM 实例、网络变更、重启、付费模型批次。

## 协作约定

- 实现者（general-purpose）→ 验证官 → 只读 reviewer → 原实现者修正 → 主控集成。
- 冲突由主控裁决；发现他树活跃文件重叠先停手报告。
- 子 agent 模型按用户级配置（执行 DeepSeek-V4.1-Flash / 审查 GPT-6.1-Sol / 规划 Qwen4-Max，走 Magpie）；不可用则继承并如实报告。