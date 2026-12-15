# 项目热状态

## 当前阶段

精简收口已合并，开发栈保留。状态索引见 [plans 索引](../plans/README.md)，清理见 [收尾清理手册](../docs/playbooks/end-of-round-cleanup.md)。

## 活跃工作

- [题目统计与个人复盘资料](../docs/plans/2026-12-15-study-stats-review.md) 无人评测必填题单名。总览与题目统计顶部共用冻结入口。已绑定 7 个任务，TSecBench v1 曾解决 28/63。#2776 计时 11/21，缺起始快照，21 题归因未知。

- [运行质量 S1–S6](../docs/plans/2026-12-14-runtime-quality-s1-s6.md)：已完成只读统计、会话展示、复盘及离线报告。组件与独立库验收见计划 §11，未启动真实评测。

- [TSecBench v1 测前计划](../docs/plans/2026-12-14-tsecbench-v1-readiness.md)：离线报告 v1 已收口，数据核对、对比与独立抽检见计划。真实托管链路未验证，未启动评测。

- [Arena participant 接入](../docs/plans/2026-12-10-arena-participant-attempt.md)：Task 2–11 关账（已合 master），线上接口验收 PASS；残留见 `.superpowers/sdd/`。
- [渗透遗产拆除](../docs/plans/2026-12-03-pentest-demolition-impl.md) / [服务自检](../docs/plans/2026-12-04-self-check-impl.md) / [Benchmark 技能沉淀](../docs/plans/2026-12-01-benchmark-harness-skill-retro-impl.md) / [复盘证据一期](../docs/plans/2026-12-03-task-retro-skill-evidence.md)：已实施通过回归，均待用户验收（生产迁移未执行，冻结镜像不重建）。
- 设置同步与平台页重排（`ece1233`）、离线知识库重建（`7652279`→`0031ad3`）：已提交未 push，验证通过。
- [Arena 托管适配](../docs/arena-image-contract.md) / [并发调度](../docs/plans/2026-12-13-arena-worker-parallel-impl.md)（`e1d65a4`） / [能力迁移](../docs/plans/2026-12-13-arena-capability-migration.md)（`4fdcf16`）：`-race` 全绿；待拍板镜像发布与重跑。
- [复盘 Judge/Skills/镜像回归](../docs/plans/2026-12-14-retro-judge-skills-regression.md)：P1–P3 已提交 `9663396`（P3 未浏览器验收，P4 未开工）。
- [多阶段/Hard/多 Flag 渗透专项](../docs/plans/2026-12-14-hard-multistage-multiflag-pentest.md)：S1–S4 已落地并通过隔离库单测与 `tsc`（`task_challenge_state`、弹性预算/Milestone Bonus/热容器 TTL、`update_foothold_state` + 置顶注入、Phase 2 收敛、前端 4 面板），待 S5 重编开发栈与实题验收（未提交）。

## 阻塞与下一步

- 去上游：镜像与验收库已备份，两个验收容器已移除；保留 `ctftutor_pgdata`、共享 `data/`/`skills/` 和开发库 `ctftutor-postgres`。本地旧 `ARTEX_*` 需改 `CTF_*`（无兼容）；新功能镜像发布另验。
- 「CTF 平台网关 VPN 连接层」交并行会话（另树、方案先行），主树与其分支隔离互不触碰。
- `data/archives/pg-backup-2026-11-12-pre-cleanup.sql.gz` 约 **2026-12-18** 后删（靠本行提醒）。
- 11-16 编排任务 accepted，复盘门禁关闭；[新计划](../docs/plans/2026-11-19-solve-run-dual-mode.md)已实施并获验收；本地 NYUUctf/DeepSeek 已授权，其他真实平台逐次授权。
- 学习待办：按[建题与收验步骤](../docs/playbooks/operations.md#建题输入与会话显示分别检查)核对，理解[派发/MCP/历史区别](../docs/playbooks/concepts.md#本地智能体派发mcp-与会话历史)。凭据轮换未授权未执行；`.qoder/`、`secrets/` 不提交。后续安全事项：资产 `auth` 凭据与复习通知渠道仍明文，CONNECT passthrough 的既有 ScopeGuard 缺口未修。

## 索引

[文档与 owner](../docs/index.md) · [当前实现](../docs/architecture.md) · [操作入口](../docs/deploy.md) · [历史快照](../changelog/2026-11-16-project-state-snapshot.md)
