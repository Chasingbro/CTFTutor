# 项目热状态

## 当前阶段

精简与收口轮（2026-11-18）已合并 master 并执行完清理门禁：释放磁盘约 14.2GB，
正式测试与脚本零触碰，收尾协议固化为 [收尾清理手册](../docs/playbooks/end-of-round-cleanup.md)。
当前开发栈不受影响（`dev.sh` + `ctftutor-postgres` 保留）。唯一状态见 [plans索引](../plans/README.md)。

## 活跃工作

- [009](../plans/README.md)：已合并。
- 隔离执行：[证据](../docs/checkpoints/isolated-execution-backends.md)；U10/U11/U12 四格真实客户端、U13 live 浏览器派题/取消通过；IPv6 spoof `not_run` 已接受，无测试资源残留；[统一协作计划](../docs/plans/2026-11-23-1010-feat-isolated-planner-worker-plan.md)仅规划。

- 精简与收口：**done**（`63c5b76` 合并）。计划书 [docs/plans/2026-11-18-lean-and-doc-consolidation.md](../docs/plans/2026-11-18-lean-and-doc-consolidation.md)；CHANGELOG 有释放量明细。
- 去上游自建镜像：**accepted（2026-11-19 用户确认）**，P0–P3 已合并并推送；`ctftutor:local` 已重建为 `f8ff2e8a32aa`（7.42GB，源码快照 `57d891f`，不含后续 solve-run）。镜像压缩包及验收库导出已本机保存并校验；Windows 检出行尾由 `.gitattributes` 固定。证据见 [计划书](../docs/plans/2026-11-16-de-upstream-self-hosted-image.md)。
- 统一工作区/Task13：**accepted（2026-11-18）**；E04 实机收尾与 E07 双运行列后续。
- 平台适配层：GZCTF 本机四项实测通过；NSSCTF 统计相关操作待授权（[任务卡](../tasks/2026-11-18-gzctf-local-verify/card.md)）。

- 解题运行统一化：**accepted（2026-11-19 用户确认）**；U1–U8 及 Claude/pi 真机、隔离 runner 验收见[任务卡](../tasks/2026-11-19-solve-run-dual-mode/card.md)。任务卡顶部验收结论有效，表内部分「待真机」旧描述尚需该模块维护者收敛。两个 runner 候选文件已在本轮收编为正式部署配置。
- runner 发布验收：**U1–U6 accepted（2026-11-19，偏差接受）**；发布物 `cdec49081bff`、V6 与回滚证据见[checkpoint](../docs/checkpoints/runner-release-acceptance.md)；正式切换已执行（9787/9788，待验收）；已合并并 push 至 `cdec490`。
- Windows 本机连接器：**accepted（2026-11-20，范围=连接器 + 外部 CLI 识别/接入）**；证据/未证项见[checkpoint](../docs/checkpoints/windows-agent-connector.md)；已合并 `fca9970`（未 push）；自动判题 V6 与产品化 bypass 待补。

## 阻塞与下一步

- 去上游：镜像与验收库已备份，两个验收容器已移除；保留 `ctftutor_pgdata`、共享 `data/`/`skills/` 和开发库 `ctftutor-postgres`。本地配置如用旧 `ARTEX_*` 需改为 `CTF_*`（无兼容）；新功能镜像发布另行验证，不把旧快照宣称为最新 master。
- 用户已将「CTF 平台网关 VPN 连接层」方向交并行会话（另树、方案先行），主树与其以分支隔离，互不触碰对方文件。
- `data/archives/pg-backup-2026-11-12-pre-cleanup.sql.gz` 保留至约 **2026-12-18** 后删（无自动机制，靠本行提醒）。
- 11-16 编排任务 **accepted**，复盘门禁关闭；本次[原文更正](../feedback/2026-11-16-agent-orchestration.md#本次原文回填与更正2026-11-19)是新计划依据：输入/会话映射与校验、CLI 生命周期、人工派题与无人值守评测；范围已确认，[新计划](../docs/plans/2026-11-19-solve-run-dual-mode.md)已实施并获验收；后续真实平台或付费运行仍须逐次授权。Q3 账号通知保留，平台适配层问卷待填。
- 学习待办：按[建题与收验步骤](../docs/playbooks/operations.md#建题输入与会话显示分别检查)核对，理解[派发/MCP/历史区别](../docs/playbooks/concepts.md#本地智能体派发mcp-与会话历史)。凭据轮换未授权未执行；`.qoder/`、`secrets/` 不提交。

## 索引

[文档与owner](../docs/index.md) · [当前实现](../docs/architecture.md) · [操作入口](../docs/deploy.md) · [历史快照](../changelog/2026-11-16-project-state-snapshot.md)
