# 项目热状态

## 当前阶段

统一建题/填题助手已保存在 `integration/doc-governance-unified-workspace`，整合提交 `c1186d1`，普通 merge `a47f1f2` 保留原功能分支历史；未合入 master。提交与树证据见 [治理记录](../docs/checkpoints/2026-11-16-doc-governance.md#2026-11-17-整合保存与验证交接)。
计划012 P0–P3已实现并技术复验；唯一状态见 [plans索引](../plans/README.md)。P4两真实任务观察、用户复盘、传播审阅与轮换仍开放，不将整份计划标done或accepted。

## 活跃工作

- 统一工作区：DB 回归已复验，`server` 全包 606 PASS / 0 FAIL / 3 SKIP；原唯一失败为测试硬编码 `id=1` 的隔离缺陷，已改为自建 owner。UI 隔离副本依赖链修复后仍未完成业务断言，Task13 不据局部通过关闭。证据见 [技术证据](../docs/checkpoints/2026-11-17-unified-workspace-acceptance.md#13-技术证据摘要非用户验收)。
- 智能体编排：已合并且 claude 已实跑；pi 与有效平台账号链路待测，见 [任务卡](../tasks/2026-11-16-agent-orchestration/card.md)。
- 平台适配层：NSSCTF统计相关操作待授权、GZCTF无实例，见 [任务卡](../tasks/2026-11-16-platform-adapter-framework/card.md)。
- AgentPlatformHub：外部API真链路与SSE边界见 [任务卡](../tasks/2026-11-15-agent-platform-hub/card.md)。
- 治理：未决项与历史标题去向见 [验证记录](../docs/checkpoints/2026-11-16-doc-governance.md)。

## 阻塞与下一步

- 主热状态与新历史快照已脱敏；git历史及其他传播未消除，凭据轮换未授权、未执行。
- 两份11-16问卷及R1–R3仍待用户回答；反馈HTML的历史浏览器通过不等于产品UI或用户accepted。
- 等待测试agent返回DB失败定位及依赖重建后的UI实际结果，再由单一收尾者登记；不预测通过、不宣称全绿。全仓既有Biome问题未消除。
- 现有前端5174未停；不轮换凭据、不执行真实外部路径或额度消耗。`.qoder/`不提交；本轮文档写者不改源码、package/lock，不commit。

## 索引

[文档与owner](../docs/index.md) · [当前实现](../docs/architecture.md) · [操作入口](../docs/deploy.md) · [历史快照](../changelog/2026-11-16-project-state-snapshot.md)
