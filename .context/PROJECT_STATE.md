# 项目热状态

## 当前阶段

精简收口已合并；当前开发栈保留。唯一状态见 [plans索引](../plans/README.md)，清理规则见 [收尾清理手册](../docs/playbooks/end-of-round-cleanup.md)。

## 活跃工作

- Benchmark harness + 技能自动沉淀：**P6-1 技术验收通过（2026-12-02，未 push）**；独立栈真实 direct_cli 批次 8/10、reviewer 产出 3 条提案、M3 应用→验证→自动回滚通过；用户验收待。设计/计划：[设计](../docs/plans/2026-12-01-benchmark-harness-skill-retro-design.md) · [计划](../docs/plans/2026-12-01-benchmark-harness-skill-retro-impl.md)。
- 侧栏帮填副驾：**done（2026-12-01 按当前版本收尾，已提交）**；P0–P6 全阶段过审，独立实机 35 passed / 0 failed / 1 blocked（独立库无 LLM 配置）+ 真实浏览器 4 链路通过（4 项非阻断 UI 打磨留后续）。[计划](../docs/plans/2026-11-26-sidebar-form-assistant-impl.md) · [P6证据](../docs/checkpoints/sidebar-form-assistant.md)
- [009](../plans/README.md)：已合并。
- 隔离执行：[证据](../docs/checkpoints/isolated-execution-backends.md)；U10/U11/U12 四格、U13 浏览器通过；IPv6 spoof `not_run` 已接受。
- 统一解题 planner_worker：U1–U8 验收绿，已合并 master；浏览器/付费待授权。[checkpoint](../docs/checkpoints/unified-planner-worker-acceptance.md)。
- 精简与收口：**done**（`63c5b76` 合并）。[计划书](../docs/plans/2026-11-18-lean-and-doc-consolidation.md)。
- 去上游自建镜像：**accepted（2026-11-19）**，`ctftutor:local` `f8ff2e8a32aa`（`57d891f`）。[计划书](../docs/plans/2026-11-16-de-upstream-self-hosted-image.md)。
- 统一工作区/Task13：**accepted（2026-11-18）**；平台适配层 GZCTF 实测通过（[任务卡](../tasks/2026-11-18-gzctf-local-verify/card.md)）。
- 解题运行统一化：**accepted（2026-11-19）**（[任务卡](../tasks/2026-11-19-solve-run-dual-mode/card.md)）；runner 发布：**U1–U6 accepted**（`cdec490`，9787/9788，[checkpoint](../docs/checkpoints/runner-release-acceptance.md)）。
- Windows 本机连接器：**accepted（2026-11-20）**，已合并 `fca9970`（未 push），[checkpoint](../docs/checkpoints/windows-agent-connector.md)。

## 阻塞与下一步

- 去上游：镜像与验收库已备份，两个验收容器已移除；保留 `ctftutor_pgdata`、共享 `data/`/`skills/` 和开发库 `ctftutor-postgres`。本地配置如用旧 `ARTEX_*` 需改为 `CTF_*`（无兼容）；新功能镜像发布另行验证，不把旧快照宣称为最新 master。
- 用户已将「CTF 平台网关 VPN 连接层」方向交并行会话（另树、方案先行），主树与其分支隔离互不触碰。
- `data/archives/pg-backup-2026-11-12-pre-cleanup.sql.gz` 约 **2026-12-18** 后删（靠本行提醒）。
- 11-16 编排任务 **accepted**，复盘门禁关闭；本次[原文更正](../feedback/2026-11-16-agent-orchestration.md#本次原文回填与更正2026-11-19)是新计划依据：输入/会话映射与校验、CLI 生命周期、人工派题与无人值守评测；范围已确认，[新计划](../docs/plans/2026-11-19-solve-run-dual-mode.md)已实施并获验收；本地 NYUUctf 靶场模拟与 DeepSeek 真实测试已授权（无成本上限，见 `AGENTS.md`），其他真实线上平台仍须逐次授权。Q3 账号通知保留，平台适配层问卷待填。
- 学习待办：按[建题与收验步骤](../docs/playbooks/operations.md#建题输入与会话显示分别检查)核对，理解[派发/MCP/历史区别](../docs/playbooks/concepts.md#本地智能体派发mcp-与会话历史)。凭据轮换未授权未执行；`.qoder/`、`secrets/` 不提交。

## 索引

[文档与owner](../docs/index.md) · [当前实现](../docs/architecture.md) · [操作入口](../docs/deploy.md) · [历史快照](../changelog/2026-11-16-project-state-snapshot.md)
