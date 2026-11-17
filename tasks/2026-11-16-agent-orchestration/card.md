---
status: done
acceptance_source: null
---

# 任务卡：智能体编排与拉题主流程化（AgentOrchestration）

- 日期：2026-11-16
- 状态：done（实现完成，等待用户验收；实现计划见 docs/plans/2026-11-16-agent-orchestration-impl.md）
- 设计稿：[docs/plans/2026-11-16-agent-orchestration.md](../../docs/plans/2026-11-16-agent-orchestration.md)
- 分支：`feat/agent-orchestration`（基于 `feat/platform-adapter-framework`）

## 一句话说清

把 agenthub 从「线上 API 平台」升级为「CLI/API 混合智能体枢纽」：本机 claude 形态的智能体经内建 MCP 工具解题（flag 仍由本地探针裁决），题库页把「从 CTF 平台拉题」变成与「新建题目」并列的主入口（人工选定或 LLM 一句话找题 → 对齐预览 → 指派）。

## 已拍板项（2026-11-16 用户确认）

| # | 问题 | 结论 |
|---|---|---|
| D1 | 智能体形态 | 混合列表：CLI 型（spawn 外部智能体当 solver）+ API 型（现有会话式） |
| D2 | CTFTutor 给智能体的能力通道 | 内建 MCP server（`/mcp`），会话级令牌 |
| D3 | 拉题入口 | 拆分按钮（悬停/点击展开「从 CTF 平台拉题」）+ 内嵌四步弹窗 |

## 交付清单

- P1：`agent_connections` 五值 + 六新列幂等迁移 + seed；连接 API CLI 校验（argv 直构/LookPath）；`agenthub/cli` 包；管理页 CLI 表单与型别徽标。
- P2：`POST /mcp` 手写 JSON-RPC + 会话令牌（24h、绑 session→task、禁用/终态即失效）；七工具（brief/scope/probe/submit_flag/report_progress/extend_env/get_attachment）。
- P3：spawn supervisor（进程表/取消/超时/Windows `taskkill /T`）；claude stream-json 解析；CLI 派发全链路（平台环境前置、令牌、mcp-config 0600、流式 turns、取消、孤儿处置）。
- P4：LLM 找题端点（真实清单 ≤500 + 白名单防幻觉 + 空结果合法）；拆分按钮 + 四步拉题弹窗；AI 找题前端接线。
- P5：会话视图（进度阶段条/工具徽标/取消按钮）、详情页会话入口、指派型别标注。

## 验收证据

- 后端：`go test ./db/ ./server/ ./agenthub/...` 在独立库（`artex_test_final`）全绿。
- 前端：`tsc --noEmit` 与 `biome check`（改动文件）0 新增错误。
- UI 实点（headless Edge + CDP）：CLI 连接表单（command 出现、base_url 隐藏、列表 CLI 徽标）；拆分按钮悬停/点击菜单 + 四步弹窗（5 个账号选项）；会话视图阶段条（recon）、工具徽标（Bash · ls -la）、取消按钮。
- 安全审查：独立合规审查 0 Critical；Important 项（附件路径、总开关/禁用旁路、令牌吊销、solve 闸门）已修复并补测试。

## 剩余验证与用户反馈

- claude 真机与合并已被 merge `38f3f8e` 后续证据解决，不再申请重启/合并。
- pi headless、有效平台账号的选题→建题→指派链路仍未实测。
- Q1、R1–R3 仍待填写，不置 accepted。
- 证据：[脱敏旧热状态](../../changelog/2026-11-16-project-state-snapshot.md)。
