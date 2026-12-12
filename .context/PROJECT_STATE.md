# 项目热状态

## 当前阶段

精简收口已合并；当前开发栈保留。唯一状态见 [plans索引](../plans/README.md)，清理规则见 [收尾清理手册](../docs/playbooks/end-of-round-cleanup.md)。

## 活跃工作

- [渗透遗产拆除](../docs/plans/2026-12-03-pentest-demolition-impl.md)：企业范围/ICP 残留与全局/任务资产拦截已删；历史 pentest 任务以 `execution_retired_at` 永久退出准入、两条入队路径及旧存档恢复。隔离 PG 新建/两轮迁移/11-12 快照回放均通过；最终六包独立库回归通过。构建、前端检查与六包回归通过；Docker 阶段工具镜像已冻结（slim 4.82GB，见 [快照](../docs/checkpoints/2026-12-04-tool-image-stage.md)）；后续用 `./dev.sh`，不重建镜像。[生产迁移/回滚方案](../docs/plans/2026-12-04-prod-db-migration.md)已出、未执行；用户验收未完成。
- [服务自检](../docs/plans/2026-12-04-self-check-impl.md)：Task 1–8 与 deferred-minor 收口完成并逐轮审核；心跳、owner-only API、热配置、探测、导航过滤与日志脱敏落地。整包回归、[浏览器验收](../docs/checkpoints/2026-12-06-self-check-browser.md)通过；待用户验收。不重建冻结镜像。

- Benchmark harness + 技能自动沉淀：历史 P6-1 验收通过，本轮合成栈复验通过；评测详情未接提案入口，待用户验收，未提交推送。[设计](../docs/plans/2026-12-01-benchmark-harness-skill-retro-design.md) · [计划](../docs/plans/2026-12-01-benchmark-harness-skill-retro-impl.md)。
- 任务复盘与技能调用证据：**第一阶段 done（2026-12-03，待用户验收）**。三态决策／共同踩坑点／模板/技能/提示词候选、只读技能目录与调用观测（生产未观测显式标注）、报告冻结统计已落地；独立库 18 项后端合同与前端 19 项逻辑测试通过；无运行的一键复验、试用与正式写入属第二阶段，未开工。[计划](../docs/plans/2026-12-03-task-retro-skill-evidence.md)。
- 工作台收口：待用户验收。[记录](../docs/plans/2026-12-12-task-workbench-closeout.md)。
- 已完成（历史，链接见 [plans 索引](../docs/plans/) 与 [checkpoints](../docs/checkpoints/)）：侧栏帮填副驾、隔离执行 U10–U13、统一 planner_worker、精简收口、去上游镜像、工作区/Task13、解题运行统一化、runner U1–U6、Windows 连接器。

## 阻塞与下一步

- 去上游：镜像与验收库已备份，两个验收容器已移除；保留 `ctftutor_pgdata`、共享 `data/`/`skills/` 和开发库 `ctftutor-postgres`。本地配置如用旧 `ARTEX_*` 需改为 `CTF_*`（无兼容）；新功能镜像发布另行验证，不把旧快照宣称为最新 master。
- 用户已将「CTF 平台网关 VPN 连接层」方向交并行会话（另树、方案先行），主树与其分支隔离互不触碰。
- `data/archives/pg-backup-2026-11-12-pre-cleanup.sql.gz` 约 **2026-12-18** 后删（靠本行提醒）。
- 11-16 编排任务 **accepted**，复盘门禁关闭；[原文更正](../feedback/2026-11-16-agent-orchestration.md#本次原文回填与更正2026-11-19)是新计划依据，[新计划](../docs/plans/2026-11-19-solve-run-dual-mode.md)已实施并获验收；本地 NYUUctf 模拟与 DeepSeek 真实测试已授权，其他真实平台仍须逐次授权。平台适配层问卷待填。
- 学习待办：按[建题与收验步骤](../docs/playbooks/operations.md#建题输入与会话显示分别检查)核对，理解[派发/MCP/历史区别](../docs/playbooks/concepts.md#本地智能体派发mcp-与会话历史)。凭据轮换未授权未执行；`.qoder/`、`secrets/` 不提交。后续安全事项：资产 `auth` 凭据与复习通知渠道配置仍明文存储，CONNECT passthrough 的既有 ScopeGuard 缺口未在本轮拆除中修复。

## 索引

[文档与owner](../docs/index.md) · [当前实现](../docs/architecture.md) · [操作入口](../docs/deploy.md) · [历史快照](../changelog/2026-11-16-project-state-snapshot.md)
