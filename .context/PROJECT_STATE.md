# 项目热状态

## 当前阶段

精简与收口轮（2026-11-18）已合并 master 并执行完清理门禁：释放磁盘约 14.2GB，
正式测试与脚本零触碰，收尾协议固化为 [收尾清理手册](../docs/playbooks/end-of-round-cleanup.md)。
当前开发栈不受影响（`dev.sh` + `ctftutor-postgres` 保留）。唯一状态见 [plans索引](../plans/README.md)。

## 活跃工作

- 精简与收口：**done**（`63c5b76` 合并）。计划书 [docs/plans/2026-11-18-lean-and-doc-consolidation.md](../docs/plans/2026-11-18-lean-and-doc-consolidation.md)；CHANGELOG 有释放量明细。
- 去上游自建镜像：**P0–P3 done（2026-11-19，待用户验收）**，已 ff-only 合并 master（P1 `8708698`、P2 `f4c1b25`、P3 本轮 docs 提交，**未 push**）。P2 品牌改名/图标；P3 文档契约收口（AGENTS 8185B、deploy 增镜像备份迁移、ctf-rev 工具口径）。数据面保留（用户名 ARTEX / artex_token / PG 库名）。镜像重建 7.42GB；P3 未做镜像 tar 备份（D: 仅 1.8GB 可用，待指定落盘位置）。证据见 [计划书 §8.1/§4.6/§5.4/§6/§7](../docs/plans/2026-11-16-de-upstream-self-hosted-image.md)。
- 统一工作区/Task13：**accepted（2026-11-18）**；E04 实机收尾与 E07 双运行列后续。
- 平台适配层：GZCTF 本机四项实测通过；NSSCTF 统计相关操作待授权（[任务卡](../tasks/2026-11-18-gzctf-local-verify/card.md)）。

- 解题运行统一化（分支 `feat/solve-run-dual-mode`）：U1–U7 实现完成（校验可见性、启动闸门与租约、pi 解析、生命周期 fencing、历史分页、评测快照与调度），独立库 db/server 全绿、静态导出通过；任务卡 [tasks/2026-11-19-solve-run-dual-mode](../tasks/2026-11-19-solve-run-dual-mode/card.md)。U8 真机（Claude/pi 闭环、隔离 runner）待用户授权，未提交、未 push。

## 阻塞与下一步

- 去上游：master push 待用户指示；验收 compose 栈（`ctftutor-ctftutor-1` + `ctftutor-postgres-1`，占 9787）跑的是 P0 镜像、待用户验收后清理；本地 `.env`/`config.json` 若用旧 `ARTEX_*` 变量需手工改 `CTF_*`（无兼容）；镜像 tar 备份与 `ctftutor:local` 对齐 master 的重建待择机。
- 用户已将「CTF 平台网关 VPN 连接层」方向交并行会话（另树、方案先行），主树与其以分支隔离，互不触碰对方文件。
- `data/archives/pg-backup-2026-11-12-pre-cleanup.sql.gz` 保留至约 **2026-12-18** 后删（无自动机制，靠本行提醒）。
- 11-16 编排任务 **accepted**，复盘门禁关闭；本次[原文更正](../feedback/2026-11-16-agent-orchestration.md#本次原文回填与更正2026-11-19)是新计划依据：输入/会话映射与校验、CLI 生命周期、人工派题与无人值守评测；范围已确认，[新计划](../docs/plans/2026-11-19-solve-run-dual-mode.md)已成稿，未实施；无人值守真机需隔离环境及额度授权。Q3 账号通知保留，平台适配层问卷待填。
- 学习待办：按[建题与收验步骤](../docs/playbooks/operations.md#建题输入与会话显示分别检查)核对，理解[派发/MCP/历史区别](../docs/playbooks/concepts.md#本地智能体派发mcp-与会话历史)。凭据轮换未授权未执行；`.qoder/`、`secrets/` 不提交。

## 索引

[文档与owner](../docs/index.md) · [当前实现](../docs/architecture.md) · [操作入口](../docs/deploy.md) · [历史快照](../changelog/2026-11-16-project-state-snapshot.md)
