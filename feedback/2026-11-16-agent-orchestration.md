# 决策反馈问卷：智能体编排与拉题主流程化（2026-11-16）

- 状态：待填写
- 关联计划：[docs/plans/2026-11-16-agent-orchestration-impl.md](../docs/plans/2026-11-16-agent-orchestration-impl.md)
- 任务卡：`tasks/2026-11-16-agent-orchestration/card.md`
- 同名填写页：`2026-11-16-agent-orchestration.html`

## 背景

15 个 Task 全部实现（分支 `feat/agent-orchestration`）：CLI/API 混合智能体、内建 `/mcp`（submit_flag 唯一裁决）、
spawn 全链路、LLM 一句话找题、四步拉题弹窗、会话视图增强。实现期有若干判断需要你确认或推翻（详见设计稿 §14）。

## 待确认决策

**Q1 实现期裁定（设计稿 §14 表）**：`probe` 工具拒绝 flag_match、CLI 退出未裁决落 `failed`、
第 4 步指派未复用 DispatchPicker、`BuildClaudeArgs` 去掉 prompt 参数。
- A. 全部接受（推荐）
- B. 逐条讨论（在下方注明哪条）

**Q2 claude 真机 e2e**：需要重启 dev 后端（当前无 `/mcp`）并消耗 claude 订阅额度。
- A. 现在就跑（我重启 + 派一道题做闭环）
- B. 稍后自己跑（保留 e2e 清单）
- C. 先不跑

**Q3 拉题真机链路**：dev 库平台账号 token 已过期。
- A. 你有有效账号时告诉我，我跑「选题 → 预览 → 建题 → 指派」
- B. 暂时用假数据/单测覆盖即可

**Q4 分支收尾**：`feat/agent-orchestration` 基于 `feat/platform-adapter-framework`（39 commits 未合并）。
- A. 先合平台适配层到 master，再合本分支
- B. 两个分支各自评审后一起合
- C. 暂时都不合

## 复盘三问（R1–R3，必答门禁）

- **R1** 这次哪里卡住了？
- **R2** 哪个概念还没完全懂？
- **R3** 下次你希望自己接手哪一步？

## 后续证据校正（不代填回答）

2026-11-16 merge `38f3f8e` 已合并编排与平台适配层；claude 真机 MCP→submit_flag→done 已有后续记录，旧“待合并/待跑 claude”题失效，不再构成执行授权。证据见 [脱敏历史快照](../changelog/2026-11-16-project-state-snapshot.md)。Q1 与 R1–R3 仍未回答，问卷保持待填写；新的重启、额度消耗和平台统计操作均须独立明确确认。
