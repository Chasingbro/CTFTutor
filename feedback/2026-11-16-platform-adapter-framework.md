# 决策反馈问卷：平台适配层框架（2026-11-16）

- 状态：已处理（2026-11-22 用户回传；Q1–Q5 已定；R1–R3 已答，复盘门禁关闭；Q3 点击级验收待用户自测确认）
- 关联计划：[docs/plans/2026-11-16-platform-adapter-framework-impl.md](../docs/plans/2026-11-16-platform-adapter-framework-impl.md)
- 任务卡：`tasks/2026-11-16-platform-adapter-framework/card.md`
- 同名填写页：`2026-11-16-platform-adapter-framework.html`

## 背景

21 个 Task 中后端与前端主体已交付（P0 中立化重构 + spec 引擎 + 五个预设 + 适配器路由 + 工作台），
NSSCTF Arena 已按官方 agent 协议实测探活通过。落地过程中有几处判断需要你确认或推翻。

## 待确认决策与用户结论

**Q1 体检接口的凭据边界**：带 `account_id` 的体检现在**禁止**覆盖 `base_url`（422）。
- 理由：原实现能把解密出的 token 送向调用方任意主机，属凭据外送。
- 备选：完全禁止用存量凭据做体检（只能手填凭据）。
- **用户结论：足够**（维持现状，不做进一步收紧）。

**Q2 NSSCTF 是否继续跑「领题 → 详情 → 提交 flag」全链路**：
- A. 直接跑（会用你的测试 agent 领一道题、提交一个假 flag 验证 `correct:false` 路径，然后 abandon；
  会真实创建 attempt 并计入 rating/统计）
- B. 等你在平台侧有一道 active 题时我再跑
- C. 先不跑
- **用户结论：A 直接跑**。授权一次「领题 → 详情 → 提交假 flag 验证 `correct:false` → abandon」；
  会真实创建 attempt 并计入平台统计。执行前需用户在场、且平台侧有可领的 active 题；**本轮未执行**。

**Q3 前端点击级验收**：in-app 浏览器不可见（`NATIVE_BROWSER_VIEWPORT_UNAVAILABLE`），点击/截图被挡。
- A. 你按 5 步清单自测
- B. 我改用本机 headless Edge + CDP 自建点击验收
- C. 暂缓
- **用户结论：A 我自己按清单点**。用户自测完成并反馈前，点击级验收保持开放；
  agent 侧 headless 验收不作为用户验收的替代。

**Q4 `npm run check`**：`biome.json` schema 2.5.1 与本机 CLI 2.6.7 不匹配，命令本身跑不起来（既有问题）。
- A. 对齐 schema 版本
- B. 保持现状，前端门用 `tsc --noEmit`
- **用户结论：A 对齐 schema 版本**。经核对：锁文件与本地 CLI 均为 **2.5.1**，配置 schema 原先超前到 2.6.7；
  已将 `web/biome.json` 的 `$schema` 对齐到 2.5.1。

**Q5 列表接口 `total`**：中立 DTO 无 total 字段，接口改为 `total = len(items)`（limit≤100 时前端无感）。
- A. 接受
- B. 给 `platform.ChallengePage` 补 total 透传
- **用户结论：A 接受**。已实现：`platform/spec/client.go:363` `out.Total = len(items)`。

## 复盘三问（R1–R3，必答门禁）

- **R1 这次哪里卡住了？**
  - 回答：用户作为测试者看不到适配框架的真实流程工作选项；建议增加一个**调试级控制台日志**，观察发生了哪些动作。
  - 处置：登记为后续项（适配器动作 debug 日志，默认关闭、开时脱敏，凭据正文不入日志）；**未实现**，不阻塞本轮关闭。
- **R2 哪个概念/步骤没讲清楚？**
  - 回答：不清楚了，忘了（未指出具体概念）。
  - 处置：视为无具体缺口；后续文档按需补充，不单独建学习任务。
- **R3 下次你希望自己接手哪一步？**
  - 回答：继续做 **CTF 平台智能体适配**与**官方测试集验证环境接入**。
  - 处置：记为下一阶段方向，已写入任务卡「后续」；执行前先出方案再动手。

## 处理记录（2026-11-22）

| 项 | 回答 | 去向 |
|---|---|---|
| Q1 凭据边界 | 足够 | 仅解释不变；维持禁止覆盖 `base_url` |
| Q2 NSSCTF 全链路 | 直接跑（假 flag 后 abandon） | 授权已记录；待用户在场且有 active 题时执行，**未执行** |
| Q3 前端点击验收 | 用户按清单自测 | 验收保持开放，等用户回执 |
| Q4 biome schema | 对齐 schema 版本 | **已修**：`web/biome.json` → 2.5.1（与锁文件/CLI 一致） |
| Q5 total | 接受 | 无需改动；代码已在 `platform/spec/client.go:363` |
| R1 调试日志 | 希望看到动作 | 挂起为后续项，未实现 |
| R2 概念缺口 | 忘了/不明确 | 视为无具体缺口，关闭 |
| R3 下一步 | 平台智能体适配 + 官方测试集环境 | 记入任务卡「后续」，先方案后实施 |

复盘门禁：R1–R3 均有回答，**已关闭**。

## 后续证据校正（保留历史，不代填旧回答）

2026-11-16 merge `38f3f8e` 已合并编排与平台适配层；claude 真机 MCP→submit_flag→done 已有后续记录。
证据见 [脱敏历史快照](../changelog/2026-11-16-project-state-snapshot.md)。
2026-11-22 用户回传本问卷，Q1–Q5 与 R1–R3 均已作答；问卷由「待填写」改为「已处理」。
Q2 的真实平台动作仍属独立的外部操作：执行时会创建 attempt 并计入平台统计，需用户在场再次确认后运行。
