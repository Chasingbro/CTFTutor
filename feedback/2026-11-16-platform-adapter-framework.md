# 决策反馈问卷：平台适配层框架（2026-11-16）

- 状态：待填写
- 关联计划：[docs/plans/2026-11-16-platform-adapter-framework-impl.md](../docs/plans/2026-11-16-platform-adapter-framework-impl.md)
- 任务卡：`tasks/2026-11-16-platform-adapter-framework/card.md`
- 同名填写页：`2026-11-16-platform-adapter-framework.html`

## 背景

21 个 Task 中后端与前端主体已交付（P0 中立化重构 + spec 引擎 + 五个预设 + 适配器路由 + 工作台），
NSSCTF Arena 已按官方 agent 协议实测探活通过。落地过程中有几处判断需要你确认或推翻。

## 待确认决策

**Q1 体检接口的凭据边界**：带 `account_id` 的体检现在**禁止**覆盖 `base_url`（422）。
- 理由：原实现能把解密出的 token 送向调用方任意主机，属凭据外送。
- 备选：完全禁止用存量凭据做体检（只能手填凭据）。

**Q2 NSSCTF 是否继续跑「领题 → 详情 → 提交 flag」全链路**：
- A. 直接跑（会用你的测试 agent 领一道题、提交一个假 flag 验证 `correct:false` 路径，然后 abandon；
  会真实创建 attempt 并计入 rating/统计）
- B. 等你在平台侧有一道 active 题时我再跑
- C. 先不跑

**Q3 前端点击级验收**：in-app 浏览器不可见（`NATIVE_BROWSER_VIEWPORT_UNAVAILABLE`），点击/截图被挡。
- A. 你按 5 步清单自测
- B. 我改用本机 headless Edge + CDP 自建点击验收
- C. 暂缓

**Q4 `npm run check`**：`biome.json` schema 2.5.1 与本机 CLI 2.6.7 不匹配，命令本身跑不起来（既有问题）。
- A. 对齐 schema 版本
- B. 保持现状，前端门用 `tsc --noEmit`

**Q5 列表接口 `total`**：中立 DTO 无 total 字段，接口改为 `total = len(items)`（limit≤100 时前端无感）。
- A. 接受
- B. 给 `platform.ChallengePage` 补 total 透传

## 复盘三问（R1–R3，必答门禁）

- **R1** 这次哪里卡住了？（例如：NSSCTF 协议与预设不符、浏览器不可见、测试库污染）
- **R2** 哪个概念/步骤没讲清楚？（例如：证据闸门、ok_path 比较式、signed_url 两步下载）
- **R3** 下次你希望自己接手哪一步？（例如：直接跑真实平台验证、自己写前端、自己收尾文档）

## 后续证据校正（不代填回答）

2026-11-16 merge `38f3f8e` 已合并编排与平台适配层；claude 真机 MCP→submit_flag→done 已有后续记录，旧“待合并/待跑 claude”题失效，不再构成执行授权。证据见 [脱敏历史快照](../changelog/2026-11-16-project-state-snapshot.md)。Q1 与 R1–R3 仍未回答，问卷保持待填写；新的重启、额度消耗和平台统计操作均须独立明确确认。
