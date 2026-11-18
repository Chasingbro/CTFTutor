# 项目热状态

## 当前阶段

精简与收口轮（2026-11-18）已合并 master 并执行完清理门禁：释放磁盘约 14.2GB，
正式测试与脚本零触碰，收尾协议固化为 [收尾清理手册](../docs/playbooks/end-of-round-cleanup.md)。
当前开发栈不受影响（`dev.sh` + `ctftutor-postgres` 保留）。唯一状态见 [plans索引](../plans/README.md)。

## 活跃工作

- 精简与收口：**done**（`63c5b76` 合并）。计划书 [docs/plans/2026-11-18-lean-and-doc-consolidation.md](../docs/plans/2026-11-18-lean-and-doc-consolidation.md)；CHANGELOG 有释放量明细。
- 去上游自建镜像：**P0 done（2026-11-18，待用户验收）**，分支 `wip/deupstream-p0`（7 commit，未 push）。镜像 `ctftutor:local` 7.42GB 构建成功，compose 栈健康检查/工具链 17 项/browser MCP 真实动作/凭据检查全过；轨迹级 MCP 验证需 LLM 未做。db+server 复跑全绿（db.go 种子改动后）。实测与验收见 [计划书 §8.1/§4.6](../docs/plans/2026-11-16-de-upstream-self-hosted-image.md)。P1–P3 未动。
- 统一工作区/Task13：**accepted（2026-11-18）**；E04 实机收尾与 E07 双运行列后续。
- 平台适配层：GZCTF 本机四项实测通过；NSSCTF 统计相关操作待授权（[任务卡](../tasks/2026-11-18-gzctf-local-verify/card.md)）。

## 阻塞与下一步

- 去上游 P0 收尾：ff-only 合并 master（**不 push**，push 待用户指示）；验收 compose 栈（`ctftutor-ctftutor-1` + `ctftutor-postgres-1`，占 9787）与测试库 `ctftutor_p0_*_test` 待验收后清理。
- 用户已将「CTF 平台网关 VPN 连接层」方向交并行会话（另树、方案先行），主树与其以分支隔离，互不触碰对方文件。
- `data/archives/pg-backup-2026-11-12-pre-cleanup.sql.gz` 保留至约 **2026-12-18** 后删（无自动机制，靠本行提醒）。
- 两份 11-16 问卷及 R1–R3 仍未回答；凭据轮换未授权未执行；`.qoder/`、`secrets/` 不提交。

## 索引

[文档与owner](../docs/index.md) · [当前实现](../docs/architecture.md) · [操作入口](../docs/deploy.md) · [历史快照](../changelog/2026-11-16-project-state-snapshot.md)
