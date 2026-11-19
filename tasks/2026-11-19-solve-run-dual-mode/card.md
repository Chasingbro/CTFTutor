---
status: done
acceptance_source: null
---

# 任务卡：解题运行统一化与双模式执行

- 分支：`feat/solve-run-dual-mode`
- 计划：[docs/plans/2026-11-19-solve-run-dual-mode.md](../../docs/plans/2026-11-19-solve-run-dual-mode.md)
- 日期：2026-11-19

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
| U8 评测 UI 与真机验收 | 部分 | 评测页与导航入口已建、静态导出构建通过；Claude/pi 真机闭环与隔离 runner 验收待用户授权 |

## 已知残余

- 内置引擎「已占用」与 CLI 启动的窗口：CLI 侧锁任务行并检查 running/paused；引擎侧在 startTask 检查活跃 CLI 运行。引擎刚获准但尚未写 running 的极短窗口未额外加锁，记录为已知残余。
- 真机 Claude/pi 闭环需用户授权额度与 runner 凭据后在 U8 停点确认。

## 读取文档统计

- 已读：AGENTS.md、计划书、feedback 更正、docs/index、playbooks、db/schema、server 编排与草稿实现、web 建题组件（约 40 个文件）。
- 改动文档：feedback、tasks、.context、AGENTS.md、docs/index、playbooks（上一轮）；本轮代码为主。
