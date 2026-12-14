# 项目热状态

## 当前阶段

精简收口已合并，开发栈保留。状态索引见 [plans 索引](../plans/README.md)，清理见 [收尾清理手册](../docs/playbooks/end-of-round-cleanup.md)。

## 活跃工作

- [Arena participant 接入](../docs/plans/2026-12-10-arena-participant-attempt.md)：Task 2–11 关账（分支已合并 master）——建题、attempt 账本与 scope、评测批次融合、hosted 镜像、interactive 容器、前端面板；线上接口级验收 PASS，两轮 scoped review APPROVE。残留 triage 见 `.superpowers/sdd/`。
- [渗透遗产拆除](../docs/plans/2026-12-03-pentest-demolition-impl.md)：已实施，隔离 PG 迁移、快照回放与六包回归通过，工具镜像冻结（slim 4.82GB，见[快照](../docs/checkpoints/2026-12-04-tool-image-stage.md)），后续用 `./dev.sh`；[生产迁移/回滚](../docs/plans/2026-12-04-prod-db-migration.md) 已出未执行。均待用户验收。
- [服务自检](../docs/plans/2026-12-04-self-check-impl.md)：Task 1–8 与 deferred-minor 收口完成，回归与[浏览器验收](../docs/checkpoints/2026-12-06-self-check-browser.md)通过；待用户验收，不重建冻结镜像。
- Benchmark harness + 技能自动沉淀：历史验收与合成栈复验通过；评测详情未接提案入口，待用户验收，未提交推送。[计划](../docs/plans/2026-12-01-benchmark-harness-skill-retro-impl.md)。
- 任务复盘与技能调用证据：第一阶段 done 待验收；第二阶段（一键复验/试用/正式写入）未开工。[计划](../docs/plans/2026-12-03-task-retro-skill-evidence.md)。
- 设置同步与平台页重排（已提交 `ece1233`）：`/system/llm` 入导航、设置页四组控件、平台页三方格 + 模板 master-detail；tsc/biome 过，模板编辑态未浏览器验证。
- 离线知识库重建（已提交未 push，`7652279`→`0031ad3` 共 7 commit）：A/A2/B/C/D 落地，3 轮 GPT 审计修复；`db`/`server` 全绿，kb-pack 状态机独立库实测通过。owner 跨任务可读为已知非阻断项。
- 已完成（历史）项见 [plans 索引](../docs/plans/)。

- [Arena 托管适配](../docs/arena-image-contract.md)：gaps/hardening/v5 连通 PASS；[并发调度](../docs/plans/2026-12-13-arena-worker-parallel-impl.md)（`e1d65a4`）与[能力迁移](../docs/plans/2026-12-13-arena-capability-migration.md) M0–M3 档 2 实施并 `-race` 全绿；待拍板：镜像构建上传、重跑、interactive 预算。

- [复盘 Judge/Skills/镜像回归](../docs/plans/2026-12-14-retro-judge-skills-regression.md)：P1、P3 已验证（P3 未浏览器验收）；P2 全阶段落地（新镜像冒烟 12/12），P4 未开工；未提交。

## 阻塞与下一步

- 去上游：镜像与验收库已备份，两个验收容器已移除；保留 `ctftutor_pgdata`、共享 `data/`/`skills/` 和开发库 `ctftutor-postgres`。本地旧 `ARTEX_*` 需改 `CTF_*`（无兼容）；新功能镜像发布另验。
- 「CTF 平台网关 VPN 连接层」交并行会话（另树、方案先行），主树与其分支隔离互不触碰。
- `data/archives/pg-backup-2026-11-12-pre-cleanup.sql.gz` 约 **2026-12-18** 后删（靠本行提醒）。
- 11-16 编排任务 accepted，复盘门禁关闭；[新计划](../docs/plans/2026-11-19-solve-run-dual-mode.md)已实施并获验收；本地 NYUUctf/DeepSeek 已授权，其他真实平台逐次授权。
- 学习待办：按[建题与收验步骤](../docs/playbooks/operations.md#建题输入与会话显示分别检查)核对，理解[派发/MCP/历史区别](../docs/playbooks/concepts.md#本地智能体派发mcp-与会话历史)。凭据轮换未授权未执行；`.qoder/`、`secrets/` 不提交。后续安全事项：资产 `auth` 凭据与复习通知渠道仍明文，CONNECT passthrough 的既有 ScopeGuard 缺口未修。

## 索引

[文档与 owner](../docs/index.md) · [当前实现](../docs/architecture.md) · [操作入口](../docs/deploy.md) · [历史快照](../changelog/2026-11-16-project-state-snapshot.md)
