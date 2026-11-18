# 项目热状态

## 当前阶段

统一建题/填题助手已合入 master（merge `216c94b`，含整合提交 `c1186d1` 与原功能分支 17 个提交历史），未 push。Task13 不据局部技术验证关闭。
计划012 P0–P3已实现并技术复验；唯一状态见 [plans索引](../plans/README.md)。P4两真实任务观察、用户复盘、传播审阅与轮换仍开放，不将整份计划标done或accepted。

## 活跃工作

- 统一工作区：图片生命周期、页内预览解码/关闭、1440/1024/390手填不指派保存已实测；用户确认预览外观正常并同意局部收尾。预览/SSE测试13 PASS，类型检查通过；完整Task13及模型/平台/solver路径仍开放。证据见 [局部验收](../docs/checkpoints/2026-11-17-unified-workspace-acceptance.md#2026-11-18-页内预览修复与最终交互补测)。
- 导航修复：助手「打开已保存的题目表单」点击无导航已定位（长对话把按钮挤出视口）并修复，master `b88a254`；CDP 三视口通过，真实浏览器复测待验收会话，见 [任务卡](../tasks/2026-11-18-draft-assistant-nav-fix/card.md)。
- 智能体编排：已合并且 claude 已实跑；pi 与有效平台账号链路待测，见 [任务卡](../tasks/2026-11-16-agent-orchestration/card.md)。
- 平台适配层：NSSCTF统计相关操作待授权；GZCTF 本机验证 blocked（守护进程下载官方镜像吞吐过低，四项实测未跑；源码级证据与 runbook 已入库），见 [任务卡](../tasks/2026-11-18-gzctf-local-verify/card.md)。
- AgentPlatformHub：外部API真链路与SSE边界见 [任务卡](../tasks/2026-11-15-agent-platform-hub/card.md)。
- 治理：未决项与历史标题去向见 [验证记录](../docs/checkpoints/2026-11-16-doc-governance.md)。

## 阻塞与下一步

- 主热状态与新历史快照已脱敏；git历史及其他传播未消除，凭据轮换未授权、未执行。
- 两份11-16问卷及R1–R3仍待用户回答；反馈HTML的历史浏览器通过不等于产品UI或用户accepted。
- 当前局部验收已获用户确认；其余完整路径仍需独立授权与实测，不宣称全产品全绿。全仓既有Biome问题未消除。
- 现有前端5174未停；不轮换凭据、不执行真实外部路径或额度消耗。`.qoder/`不提交；本轮文档写者不改源码、package/lock，不commit。

## 索引

[文档与owner](../docs/index.md) · [当前实现](../docs/architecture.md) · [操作入口](../docs/deploy.md) · [历史快照](../changelog/2026-11-16-project-state-snapshot.md)
