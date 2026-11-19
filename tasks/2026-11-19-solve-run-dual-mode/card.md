---
status: accepted
acceptance_source: docs/plans/2026-11-19-solve-run-dual-mode.md
---

# 任务卡：解题运行统一化与双模式执行

- 分支：`feat/solve-run-dual-mode`
- 计划：[docs/plans/2026-11-19-solve-run-dual-mode.md](../../docs/plans/2026-11-19-solve-run-dual-mode.md)
- 日期：2026-11-19
- 验收：2026-11-19 用户确认接受（Claude/pi 真机、隔离 runner、UI 动线均通过）

## 单元进展

| 单元 | 状态 | 证据 |
|---|---|---|
| U1 草稿校验可见性 | done | `challenge-validation.test.ts` 通过；`TestChallengeDraftFieldRules` + `TestChallengeDraft*` 在独立库通过；浏览器验收待做 |
| U2 启动闸门与租约 | done | `TestAdmitCLIRun*`、`TestCloseAgentRunFencesStaleEpoch`、`TestRenewAgentLeaseGuards`、结算回归在独立库通过（77s 实数执行） |
| U3 Claude/pi 事件归一 | done | `agenthub/cli` 解析单测 + `TestPiStreamPersistsTurns`（假 CLI）通过 |
| U4 生命周期 fencing | done | `TestCloseAgentRunFencesStaleEpoch`、`TestRenewAgentLeaseGuards`、取消/超时守卫与重启回收 |
| U5 历史定位 | done（UI 实点待做） | `ListAgentTurnsBefore` + latest/before/since 接口；执行区游标分页与深链接 `&session=`；tsc 通过 |
| U6 评测隔离 | done | `TestEvaluationSnapshotFrozenAndIdempotent`、`TestEvaluationAttemptDoesNotBorrowTemplateEvidence` |
| U7 批次调度 | done | `TestEvaluationCancelStopsDispatch`、并发上限与汇总；调度循环 5s |
| U8 真机（pi） | **通过（2026-11-19）** | runner 容器内 `pi-cli` 一次运行：session 3 `done`、`flag_probe_id` 非空（flag_match 通过）、任务 2 `done`、5 条回合含 `mcp__ctftutor__get_task_brief`；native_session_id 已记。凭据由 `CTF_PI_CONFIG_SEED` 显式播种（本轮修复：运行目录同样隔离登录态）。 |
| U8 真机（Claude） | **通过（2026-11-19）** | 走宿主 Magpie（DeepSeek）：`ctftutor-model` 只转发 3425，入口改写容器内 settings 副本的 `ANTHROPIC_BASE_URL`；容器以非 root（uid 10001）运行以通过 `--dangerously-skip-permissions` 检查。session 4 `done`、`flag_probe_id` 非空、任务 1 `done`、14 条回合（ToolSearch/Bash/progress）。第三方模型名仅产生 `unrecognized_model` stderr 警告。 |
| U8 隔离验收 | **通过（2026-11-19，internal + allowlist 代理）** | `ctftutor-secure` internal 网络 + `ctftutor-egress` 允许列表代理：`blocked-host-loopback`、`readonly-host-config`、容器内无 flag 明文、`mcp-self:401`、未列域名拒绝/模型域名可连；同一环境下 pi 再跑一次仍 `done`、探针通过。默认 bridge 方案下曾实测 `REACHED_HOST_LOOPBACK`，不得直接沿用。 |
| U8 评测 UI 与真机验收 | 部分 | 浏览器实点通过（headless Edge + CDP）：必填 `*` 与空表单拦截、`/ctf/evaluations` 表单与预算、深链接 `?tab=execution&session=` 选中运行并显示「失败/flag 探针未通过/回合 1」；批次经 UI 启动后 completed，尝试任务即时可见（修复：尝试任务未登记 Manager 导致 404，已补 RegisterCreatedTask）。Claude/pi 真机与隔离 runner 待用户提供环境 |

## 已知残余

- 内置引擎「已占用」与 CLI 启动的窗口：CLI 侧锁任务行并检查 running/paused；引擎侧在 startTask 检查活跃 CLI 运行。引擎刚获准但尚未写 running 的极短窗口未额外加锁，记录为已知残余。
- 真机 Claude/pi 闭环需用户授权额度与 runner 凭据后在 U8 停点确认。

## 读取文档统计

- 已读：AGENTS.md、计划书、feedback 更正、docs/index、playbooks、db/schema、server 编排与草稿实现、web 建题组件（约 40 个文件）。
- 改动文档：feedback、tasks、.context、AGENTS.md、docs/index、playbooks（上一轮）；本轮代码为主。
